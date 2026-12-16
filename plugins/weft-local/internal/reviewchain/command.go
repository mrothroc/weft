package reviewchain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
	"wefthq.dev/weft/plugins/weft-local/scriptrun"
)

// DefaultCommandTimeout bounds one command review when CommandPort.Timeout is
// zero. The caller's context deadline always applies on top of it.
const DefaultCommandTimeout = 10 * time.Minute

const commandCaptureLimit = 1 << 20

// CommandPort runs one configured command reviewer. It resolves the executable
// from the provider tuple under WEFT_GATE_SCRIPT_ROOT, validates the executable
// and the script before launch and immediately before execution, and decodes
// the single V1 response with the reviewer package. Every failure is a
// retryable no-verdict; the script can never choose the review root.
type CommandPort struct {
	// Timeout bounds each run. Zero uses DefaultCommandTimeout.
	Timeout time.Duration
	// Env carries extra allowlisted variables into the launched executable
	// (for example the operator's CLI name). The child never inherits host
	// credentials or store handles; only the explicit base allowlist and these
	// entries are passed.
	Env []string
}

// Review implements Port for kind command.
func (p CommandPort) Review(ctx context.Context, spec ReviewerSpec, request reviewer.Request, _ []codegate.CodeFile) reviewer.Outcome {
	if err := requireCommandSpec(spec, request); err != nil {
		return reviewer.Outcome{Reason: err.Error()}
	}
	executable := filepath.Join(spec.Provider.DiscoverySource, spec.Provider.PluginID, spec.Provider.Component)
	if _, err := validateCommandPath(executable); err != nil {
		return reviewer.Outcome{Reason: "command reviewer executable refused: " + err.Error()}
	}
	if _, err := validateCommandPath(spec.ScriptPath); err != nil {
		return reviewer.Outcome{Reason: "command reviewer script refused: " + err.Error()}
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return reviewer.Outcome{Reason: "command reviewer request could not be encoded"}
	}
	args := append([]string{"--once", "--script", spec.ScriptPath, "--"}, spec.Args...)

	// Re-resolve both paths immediately before launch so a component swapped
	// after validation is refused rather than executed.
	execPath, err := validateCommandPath(executable)
	if err != nil {
		return reviewer.Outcome{Reason: "command reviewer executable refused: " + err.Error()}
	}
	scriptPath, err := validateCommandPath(spec.ScriptPath)
	if err != nil {
		return reviewer.Outcome{Reason: "command reviewer script refused: " + err.Error()}
	}
	result := execproc.Run(ctx, execproc.Spec{
		Binary:          execPath,
		Args:            args,
		Stdin:           bytes.NewReader(raw),
		Dir:             filepath.Dir(scriptPath),
		ReplaceEnv:      true,
		Env:             commandEnvironment(p.Env),
		Timeout:         p.timeout(),
		WaitDelay:       execproc.CLIWaitDelay,
		MaxCaptureBytes: commandCaptureLimit,
	})
	outcome := reviewer.DecodeOutcome(request, commandCompletion(result), []byte(result.Stdout))
	if outcome.Verdict == nil && outcome.Reason == "" {
		outcome.Reason = "command reviewer produced no verdict"
	}
	return outcome
}

func (p CommandPort) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return DefaultCommandTimeout
}

// requireCommandSpec pins the request to the configured policy entry: the
// reviewer ID, external trust and the exact provider tuple.
func requireCommandSpec(spec ReviewerSpec, request reviewer.Request) error {
	if spec.Kind != KindCommand {
		return fmt.Errorf("reviewer %q is not a command reviewer", spec.ID)
	}
	if request.Reviewer.ID != spec.ID {
		return fmt.Errorf("reviewer request %q does not match configured reviewer %q", request.Reviewer.ID, spec.ID)
	}
	if request.Reviewer.TrustKind != "external" {
		return fmt.Errorf("command reviewer %q must use external trust", spec.ID)
	}
	got, want := request.Reviewer.Provider, spec.Provider
	if got.PluginID != want.PluginID || got.DiscoverySource != want.DiscoverySource || got.Component != want.Component {
		return fmt.Errorf("reviewer request provider %s/%s/%s does not match configured %s/%s/%s",
			got.DiscoverySource, got.PluginID, got.Component, want.DiscoverySource, want.PluginID, want.Component)
	}
	return nil
}

// validateCommandPath confines a path to the gate-script root and walks its
// trust components with scriptrun, then adds the effective execute check that
// scriptrun deliberately does not own.
func validateCommandPath(path string) (string, error) {
	resolved, err := scriptrun.ValidatePath(path)
	if err != nil {
		return "", err
	}
	info, err := confinedStat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("script_path %q is not a regular file", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("script_path %q has no executable bit", path)
	}
	return resolved, nil
}

// confinedStat reads the metadata of a path scriptrun has already confined,
// through os.Root so the access is provably relative to the configured gate
// root. scriptrun owns containment and the trust walk; this only supplies the
// callers' effective execute check without a bare os.Stat on a caller path.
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

// commandEnvironment is the minimal explicit child environment: no host
// credentials or store handles. WEFT_GATE_SCRIPT_ROOT must travel so the child
// can resolve its own confined script.
func commandEnvironment(extra []string) []string {
	env := []string{"LANG=C", "LC_ALL=C", "TZ=UTC", "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0"}
	for _, key := range []string{scriptrun.RootEnv, "PATH", "HOME", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok && value != "" {
			env = append(env, key+"="+value)
		}
	}
	return append(env, extra...)
}

// commandCompletion maps the subprocess outcome to the codec's completion.
// Process failure takes priority over any captured bytes.
func commandCompletion(result execproc.Result) reviewer.Completion {
	if result.StdoutTruncated || result.StderrTruncated {
		return reviewer.Truncated
	}
	switch result.Class {
	case execproc.Success:
		return reviewer.Success
	case execproc.Timeout:
		return reviewer.Timeout
	case execproc.Cancelled:
		return reviewer.Canceled
	case execproc.StartError:
		return reviewer.StartFailed
	default:
		return reviewer.ExitFailed
	}
}

// AdapterDigest binds the normalized spec and executable bytes to replay.
// The static evaluator's secret policy is revision 2.
func AdapterDigest(spec ReviewerSpec) (string, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(spec); err != nil {
		return "", err
	}
	if spec.Kind == KindStatic {
		h.Write([]byte("static-policy-2"))
	}
	if spec.Kind == KindCommand {
		for _, path := range []string{filepath.Join(spec.Provider.DiscoverySource, spec.Provider.PluginID, spec.Provider.Component), spec.ScriptPath} {
			resolved, err := validateCommandPath(path)
			if err != nil {
				return "", err
			}
			f, err := os.Open(resolved)
			if err != nil {
				return "", err
			}
			sum := sha256.New()
			_, err = io.Copy(sum, f)
			closeErr := f.Close()
			if err != nil {
				return "", err
			}
			if closeErr != nil {
				return "", closeErr
			}
			h.Write(sum.Sum(nil))
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
