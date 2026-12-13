package pluginserver

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

const scriptCaptureLimit = 1 << 20

type scriptRunnerInput struct {
	ScriptPath string   `json:"script_path"`
	Args       []string `json:"args,omitempty"`
}

type scriptRunnerGate struct {
	roots    gateRootContext
	verifier coreplugin.LeaseRootBootstrap
}

func (g *scriptRunnerGate) Name() string        { return gatecatalog.ScriptRunner }
func (g *scriptRunnerGate) Type() gate.GateType { return gate.Deterministic }

func (g *scriptRunnerGate) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	input, evidence, err := extractScriptRunnerInput(output.Data)
	if err != nil {
		return gate.GateResult{}, malformedGateEvidence(err)
	}
	var scriptPath string
	var env []string
	var permit *coreplugin.LeaseRootPermit
	b := evidence.Binding
	if b != nil {
		refuse := func(err error) error {
			return malformedGateEvidence(fmt.Errorf("gate_bindings[%d] %q on %q -> %q: %w", b.Index, b.Gate, b.From, b.To, err))
		}
		if g.roots == nil || !filepath.IsAbs(evidence.Root) {
			return gate.GateResult{}, refuse(fmt.Errorf("bound script requires an absolute worker root"))
		}
		var root string
		ctx, root, permit, err = admitGateRoot(ctx, g.roots, g.verifier, evidence.Root, evidence.TaskID)
		if err != nil {
			return gate.GateResult{}, refuse(err)
		}
		if permit != nil {
			defer permit.Close()
			if err := permit.Recheck(ctx); err != nil {
				return gate.GateResult{}, refuse(err)
			}
		}
		env = boundScriptEnv(root)
		scriptPath, err = boundScriptPath(input.ScriptPath)
		if err != nil {
			return gate.GateResult{}, refuse(err)
		}
	} else {
		scriptPath, err = validateScriptPath(input.ScriptPath)
		if err != nil {
			return gate.GateResult{}, fmt.Errorf("scriptRunnerGate: %w", err)
		}
	}

	// Execution re-resolves scriptPath in the kernel. A non-owner cannot swap a
	// component between the trust walk and this exec: every component is
	// owner-owned and not group- or world-writable. A same-user (or root) actor
	// can already edit the scripts, so the gate does not defend against it.
	result := execproc.Run(ctx, execproc.Spec{
		Binary: scriptPath,
		Env:    env, ReplaceEnv: b != nil,
		Args:            input.Args,
		Dir:             filepath.Dir(scriptPath),
		WaitDelay:       execproc.CLIWaitDelay,
		MaxCaptureBytes: scriptCaptureLimit,
	})
	if permit != nil {
		if err := permit.Recheck(ctx); err != nil {
			return gate.GateResult{}, malformedGateEvidence(fmt.Errorf("gate_bindings[%d] %q on %q -> %q: %w", b.Index, b.Gate, b.From, b.To, err))
		}
	}
	if result.StdoutTruncated || result.StderrTruncated {
		return scriptSyntheticFailure(g.Name(), "script_output_truncated", fmt.Sprintf("script stdout/stderr exceeded the %d-byte capture limit", scriptCaptureLimit)), nil
	}
	violations, parseErr := parseScriptFindings([]byte(result.Stdout), b != nil)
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
	return parseScriptFindings(stdout, false)
}

func parseScriptFindings(stdout []byte, bound bool) ([]gate.Violation, error) {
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
		if bound {
			fields, err := jsonstrict.Object(raw, []string{"message"})
			if err != nil {
				return nil, fmt.Errorf("decode JSONL line %d: %w", line, err)
			}
			if fields["message"] != nil {
				var compact struct {
					Severity string `json:"severity"`
					Message  string `json:"message"`
				}
				if err := jsonstrict.Decode(raw, &compact); err != nil {
					return nil, fmt.Errorf("decode JSONL line %d: %w", line, err)
				}
				if !validScriptSeverity(compact.Severity) || strings.TrimSpace(compact.Message) == "" {
					return nil, fmt.Errorf("JSONL line %d requires severity and a nonblank message", line)
				}
				violations = append(violations, gate.Violation{Type: "script_finding", Severity: compact.Severity, Description: compact.Message})
				continue
			}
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

func extractScriptRunnerInput(data any) (scriptRunnerInput, worker.WorkflowGateInput, error) {
	switch data.(type) {
	case scriptRunnerInput, *scriptRunnerInput:
		input, err := unmarshalFlexibleInput[scriptRunnerInput](data)
		return input, worker.WorkflowGateInput{}, err
	}
	raw, err := workflowGateEvidenceBytes(data)
	if err != nil {
		return scriptRunnerInput{}, worker.WorkflowGateInput{}, err
	}
	return decodeScriptEvidence(raw)
}

// Do not forward the server bootstrap, credentials or a relative PATH entry.
func boundScriptEnv(root string) []string {
	var paths []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(dir) {
			paths = append(paths, dir)
		}
	}
	env := []string{"WEFT_GATE_WORKSPACE=" + root, "PATH=" + strings.Join(paths, string(os.PathListSeparator))}
	for _, key := range []string{"HOME", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
