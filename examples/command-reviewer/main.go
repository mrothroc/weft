// Command command-reviewer is the documented example review:reviewer-v1
// provider. Run with no arguments it serves the standard weft stdio plugin
// protocol over stdin/stdout (shared framing from core/plugin/transport). Run
// with `--once --script NAME -- args...` it performs exactly one review: it
// validates the V1 request, runs the confined script NAME with the request on
// stdin, validates the script's single V1 response, and prints it.
//
// The operator's own CLI reviewer is wired through the script (see
// codex-review); this binary never calls a model itself.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
	"wefthq.dev/weft/plugins/weft-local/scriptrun"
)

const (
	pluginName    = "command-reviewer"
	pluginVersion = "1.0.0"
	captureLimit  = 1 << 20
	scriptTimeout = 9 * time.Minute
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--once" {
		if err := runOnce(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, pluginName+":", err)
			os.Exit(1)
		}
		return
	}
	serveStdio()
}

// runOnce implements the reviewer-v1 one-shot contract used by the command
// reviewer port.
func runOnce(ctx context.Context, args []string) error {
	scriptName, scriptArgs, err := parseOnceArgs(args)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, captureLimit+1))
	if err != nil {
		return err
	}
	if len(raw) > captureLimit {
		return fmt.Errorf("request exceeds %d bytes", captureLimit)
	}
	request, err := reviewer.DecodeRequest(raw)
	if err != nil {
		return fmt.Errorf("invalid reviewer request: %w", err)
	}
	// Containment and trust at validation, then again immediately before launch.
	if _, err := validateScript(scriptName); err != nil {
		return err
	}
	scriptPath, err := validateScript(scriptName)
	if err != nil {
		return err
	}
	result := execproc.Run(ctx, execproc.Spec{
		Binary:          scriptPath,
		Args:            scriptArgs,
		Stdin:           bytes.NewReader(raw),
		Dir:             filepath.Dir(scriptPath),
		Timeout:         scriptTimeout,
		WaitDelay:       execproc.CLIWaitDelay,
		MaxCaptureBytes: captureLimit,
	})
	if result.StdoutTruncated || result.StderrTruncated {
		return fmt.Errorf("script output exceeds %d bytes", captureLimit)
	}
	if result.Class != execproc.Success {
		detail := strings.TrimSpace(result.Stderr)
		if detail == "" && result.Err != nil {
			detail = result.Err.Error()
		}
		return fmt.Errorf("script failed: %s", detail)
	}
	outcome := reviewer.DecodeOutcome(request, reviewer.Success, []byte(result.Stdout))
	if outcome.Verdict == nil {
		return fmt.Errorf("invalid reviewer response: %s", outcome.Reason)
	}
	_, err = os.Stdout.WriteString(result.Stdout)
	return err
}

// parseOnceArgs extracts `--script NAME` and the literal args after `--` from
// the arguments following the leading --once.
func parseOnceArgs(args []string) (string, []string, error) {
	name := ""
	i := 0
	for i < len(args) {
		switch args[i] {
		case "--script":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("--script requires a value")
			}
			name = args[i+1]
			i += 2
			continue
		case "--":
			if name == "" {
				return "", nil, fmt.Errorf("--script is required")
			}
			return name, args[i+1:], nil
		default:
			return "", nil, fmt.Errorf("unexpected argument %q", args[i])
		}
	}
	if name == "" {
		return "", nil, fmt.Errorf("--script is required")
	}
	return name, nil, nil
}

// validateScript confines the script to WEFT_GATE_SCRIPT_ROOT, walks its trust
// components and requires an execute bit. scriptrun owns containment and the
// trust walk; the execute check is the caller's (weft-local's risk assessment
// requires an effective execute check at the effect boundary).
func validateScript(name string) (string, error) {
	path, err := scriptrun.ValidatePath(name)
	if err != nil {
		return "", err
	}
	info, err := confinedStat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("script %q is not a regular file", name)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("script %q has no executable bit", name)
	}
	return path, nil
}

// confinedStat reads the metadata of a scriptrun-confined path through os.Root,
// relative to the configured gate root, so the caller never does a bare stat on
// a path derived from the script name.
func confinedStat(resolved string) (fs.FileInfo, error) {
	rootPath := strings.TrimSpace(os.Getenv(scriptrun.RootEnv))
	rootResolved, err := scriptrun.ResolveDir(rootPath)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(rootResolved, resolved)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(rootResolved)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Stat(rel)
}

// serveStdio is the standard plugin mode: negotiate once, answer heartbeat
// pings, and stop on shutdown. The actual review runs through --once.
func serveStdio() {
	reader := transport.NewReader(os.Stdin)
	writer := transport.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		return
	}
	if err := writer.WriteFrame(transport.InitResponse{
		Type:            transport.TypeInitResponse,
		Name:            pluginName,
		Version:         pluginVersion,
		ProtocolVersion: transport.ProtocolVersion,
		Components:      []string{"command_review"},
	}); err != nil {
		return
	}
	for {
		raw, err := reader.ReadFrame()
		if err != nil {
			return
		}
		var request transport.Request
		if json.Unmarshal(raw, &request) != nil {
			return
		}
		if request.Type == transport.TypeShutdown {
			return
		}
		response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID, Result: json.RawMessage(`{}`)}
		if request.Component == "plugin" && request.Method == transport.MethodPing {
			payload, _ := json.Marshal(transport.NewPingResponse(time.Now()))
			response.Result = payload
		}
		if err := writer.WriteFrame(response); err != nil {
			return
		}
	}
}
