package pluginserver

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

const scriptCaptureLimit = 1 << 20

type scriptRunnerInput struct {
	ScriptPath string   `json:"script_path"`
	Args       []string `json:"args,omitempty"`
}

type scriptRunnerGate struct{}

func (g *scriptRunnerGate) Name() string        { return gatecatalog.ScriptRunner }
func (g *scriptRunnerGate) Type() gate.GateType { return gate.Deterministic }

func (g *scriptRunnerGate) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	input, err := extractScriptRunnerInput(output.Data)
	if err != nil {
		return gate.GateResult{}, fmt.Errorf("scriptRunnerGate: %w", err)
	}
	scriptPath, err := validateScriptPath(input.ScriptPath)
	if err != nil {
		return gate.GateResult{}, fmt.Errorf("scriptRunnerGate: %w", err)
	}

	// Execution re-resolves scriptPath in the kernel. A non-owner cannot swap a
	// component between the trust walk and this exec: every component is
	// owner-owned and not group- or world-writable. A same-user (or root) actor
	// can already edit the scripts, so the gate does not defend against it.
	result := execproc.Run(ctx, execproc.Spec{
		Binary:          scriptPath,
		Args:            input.Args,
		Dir:             filepath.Dir(scriptPath),
		WaitDelay:       execproc.CLIWaitDelay,
		MaxCaptureBytes: scriptCaptureLimit,
	})
	if result.StdoutTruncated || result.StderrTruncated {
		return scriptSyntheticFailure(g.Name(), "script_output_truncated", fmt.Sprintf("script stdout/stderr exceeded the %d-byte capture limit", scriptCaptureLimit)), nil
	}
	violations, parseErr := decodeScriptFindings([]byte(result.Stdout))
	if parseErr != nil {
		return scriptSyntheticFailure(g.Name(), "script_output_invalid", parseErr.Error()+"; "+gatecatalog.ScriptOutputContract), nil
	}
	if len(violations) > 0 {
		return gate.GateResult{Passed: false, GateName: g.Name(), Violations: violations}, nil
	}
	if result.Class != execproc.Success {
		detail := strings.TrimSpace(result.Stderr)
		if detail == "" && result.Err != nil {
			detail = result.Err.Error()
		}
		return scriptSyntheticFailure(g.Name(), "script_failure", fmt.Sprintf("script failed (class=%d exit=%d): %s", result.Class, result.ExitCode, detail)), nil
	}

	return gate.GateResult{
		Passed:   true,
		GateName: g.Name(),
	}, nil
}

type scriptFinding struct {
	gate.Violation
	Code           string `json:"code,omitempty"`
	File           string `json:"file,omitempty"`
	ID             string `json:"id,omitempty"`
	Recommendation string `json:"recommendation,omitempty"`
}

func decodeScriptFindings(stdout []byte) ([]gate.Violation, error) {
	if len(bytes.TrimSpace(stdout)) == 0 {
		return nil, nil
	}
	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	scanner.Buffer(make([]byte, 64*1024), scriptCaptureLimit)
	var violations []gate.Violation
	for line := 1; scanner.Scan(); line++ {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			return nil, fmt.Errorf("JSONL line %d is empty", line)
		}
		var finding scriptFinding
		if err := jsonstrict.Decode(raw, &finding); err != nil {
			return nil, fmt.Errorf("decode JSONL line %d: %w", line, err)
		}

		kind := finding.Type
		if kind == "" {
			kind = finding.Code
		}
		if kind == "" || strings.TrimSpace(finding.Description) == "" || !validScriptSeverity(finding.Severity) {
			return nil, fmt.Errorf("JSONL line %d requires type or code, non-empty description, and severity CRITICAL/HIGH/MEDIUM/LOW/INFO", line)
		}
		description := finding.Description
		var contextParts []string
		if finding.File != "" {
			contextParts = append(contextParts, "file="+finding.File)
		}
		if finding.ID != "" {
			contextParts = append(contextParts, "id="+finding.ID)
		}
		if len(contextParts) > 0 {
			description = "[" + strings.Join(contextParts, " ") + "] " + description
		}
		if finding.Recommendation != "" {
			description += " Next: " + finding.Recommendation
		}
		violations = append(violations, gate.Violation{Type: kind, Description: description, Severity: finding.Severity})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan JSONL findings: %w", err)
	}
	return violations, nil
}

func validScriptSeverity(severity string) bool {
	switch severity {
	case "CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO":
		return true
	default:
		return false
	}
}

func scriptSyntheticFailure(gateName, kind, description string) gate.GateResult {
	return gate.GateResult{
		Passed: false, GateName: gateName,
		Violations: []gate.Violation{{Type: kind, Description: description, Severity: "CRITICAL"}},
	}
}

func extractScriptRunnerInput(data any) (scriptRunnerInput, error) {
	return unmarshalFlexibleInput[scriptRunnerInput](data)
}

// gateScriptRootEnv names the env var that designates the only directory tree
// from which the script_runner gate may execute scripts. It is fail-closed:
// if unset, the script gate refuses to run anything.
const gateScriptRootEnv = "WEFT_GATE_SCRIPT_ROOT"

// validateScriptPath confines script execution to the configured gate-script
// root and refuses a tree a non-owner could swap. Because gates.evaluate is
// reachable by an agent over the stdio protocol, an unconfined or
// attacker-swappable script_path would be an arbitrary-code-execution surface.
// The caller's path is confined lexically, then every component from the root
// down to the script is walked without following links: each must be a
// non-symlink owned by the effective uid or root and not group- or
// world-writable. The configured root may itself be a symlink (resolved once
// from trusted configuration). The gate is disabled when no root is configured.
func validateScriptPath(scriptPath string) (string, error) {
	return validateScriptPathAfterContainment(scriptPath, nil)
}

// afterContainment is nil in production; tests inject a deterministic path swap
// after lexical containment but before the trust walk.
func validateScriptPathAfterContainment(scriptPath string, afterContainment func()) (string, error) {
	if strings.TrimSpace(scriptPath) == "" {
		return "", fmt.Errorf("script_path is required")
	}
	root := strings.TrimSpace(os.Getenv(gateScriptRootEnv))
	if root == "" {
		return "", fmt.Errorf("script gate execution is disabled: %s is not configured", gateScriptRootEnv)
	}
	rootResolved, err := resolveDir(root)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", gateScriptRootEnv, err)
	}
	rel, err := scriptPathRel(rootResolved, root, scriptPath)
	if err != nil {
		return "", err
	}
	if afterContainment != nil {
		afterContainment()
	}
	if err := verifyScriptTrust(rootResolved, rel); err != nil {
		return "", err
	}
	return filepath.Join(rootResolved, rel), nil
}

// scriptPathRel confines the caller's path to the root lexically, before any
// filesystem access. A relative path is used as given; an absolute path must
// lie under the resolved root or under the configured root as written. The
// returned path is relative to the resolved root.
func scriptPathRel(rootResolved, root, scriptPath string) (string, error) {
	clean := filepath.Clean(scriptPath)
	if !filepath.IsAbs(clean) {
		if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return "", fmt.Errorf("script_path %q escapes the gate script root", scriptPath)
		}
		return clean, nil
	}
	if rel, ok := lexicalRel(rootResolved, clean); ok {
		return rel, nil
	}
	if rootAbs, err := filepath.Abs(root); err == nil {
		if rel, ok := lexicalRel(filepath.Clean(rootAbs), clean); ok {
			return rel, nil
		}
	}
	return "", fmt.Errorf("script_path %q escapes the gate script root", scriptPath)
}

// verifyScriptTrust opens the resolved root and walks every component down to
// the script with no-follow metadata lookups. One walk covers containment and
// trust; it never follows a link, so a swapped component is refused rather than
// resolved.
func verifyScriptTrust(rootResolved, rel string) error {
	root, err := os.OpenRoot(rootResolved)
	if err != nil {
		return fmt.Errorf("stat script_path: %w", err)
	}
	defer func() { _ = root.Close() }()

	rootInfo, err := root.Lstat(".")
	if err != nil {
		return fmt.Errorf("stat script_path: %w", err)
	}
	if err := scriptComponentTrust(rootInfo, ".", true, false); err != nil {
		return err
	}

	comps := strings.Split(rel, string(os.PathSeparator))
	prefix := ""
	for i, comp := range comps {
		prefix = filepath.Join(prefix, comp)
		info, err := root.Lstat(prefix)
		if err != nil {
			return fmt.Errorf("stat script_path: %w", err)
		}
		if err := scriptComponentTrust(info, prefix, false, i == len(comps)-1); err != nil {
			return err
		}
	}
	return nil
}

// resolveDir returns the absolute, symlink-resolved form of a directory path.
func resolveDir(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// lexicalRel returns candidate's path relative to root when it is root itself
// or nested under it. Both paths must already be absolute and cleaned.
func lexicalRel(root, candidate string) (string, bool) {
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return rel, true
}
