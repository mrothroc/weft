package pluginserver

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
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
