package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/transition"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

type evidenceRecordingGate struct {
	name  string
	calls int
}

func (g *evidenceRecordingGate) Name() string        { return g.name }
func (g *evidenceRecordingGate) Type() gate.GateType { return gate.Deterministic }
func (g *evidenceRecordingGate) Check(context.Context, gate.StageOutput) (gate.GateResult, error) {
	g.calls++
	return gate.GateResult{Passed: true}, nil
}
func TestGateEvidenceBoundary(t *testing.T) {
	t.Parallel()
	for _, entry := range gatecatalog.Entries {
		for _, raw := range []string{"null", "[]", "1", "{", "{} {}"} {
			t.Run(entry.Name+"/"+raw, func(t *testing.T) {
				g := &evidenceRecordingGate{name: entry.Name}
				params, _ := json.Marshal(gateEvaluateParams{GateName: entry.Name, EvidenceJSON: raw})
				_, err := evaluateGate(context.Background(), map[string]gate.Gate{entry.Name: g}, params)
				var pe *transport.ProtocolError
				expectedKind := "strict_json_upgrade_required"
				if raw == "null" {
					expectedKind = "malformed_evidence"
				}
				if !errors.As(err, &pe) || pe.Details["error_kind"] != expectedKind || g.calls != 0 {
					t.Fatalf("expected %s before Check; error=%v calls=%d", expectedKind, err, g.calls)
				}
			})
		}
	}
	for _, tc := range []struct{ name, raw string }{
		{gatecatalog.DocsCurrent, `{"root":""}`}, {gatecatalog.ScriptRunner, `{}`},
		{gatecatalog.ScriptRunner, `{"script_path":"x","args":[null]}`},
		{gatecatalog.ScriptRunner, `{"script_path":"x","args":null}`},
		{gatecatalog.ScriptRunner, `{"script_path":"x","args":false}`},
		{gatecatalog.ScriptRunner, `{"script_path":false}`},
		{gatecatalog.ScriptRunner, `{"script_path":"x","args":[1]}`}, {gatecatalog.ScriptRunner, `{"script_path":"x","extra":true}`},
		{gatecatalog.StochasticEvidence, `{"evidence":null}`}, {gatecatalog.StochasticEvidence, `{"evidence":1}`},
		{gatecatalog.Verification, `{"root":""}`}, {gatecatalog.Verification, `{"root":null}`},
		{gatecatalog.AcceptanceCheck, `{"acceptance":false}`}, {gatecatalog.AcceptanceCheck, `{"extra":"x"}`},
	} {
		t.Run(tc.name+tc.raw, func(t *testing.T) {
			g := &evidenceRecordingGate{name: tc.name}
			params, _ := json.Marshal(gateEvaluateParams{GateName: tc.name, EvidenceJSON: tc.raw})
			_, err := evaluateGate(context.Background(), map[string]gate.Gate{tc.name: g}, params)
			var pe *transport.ProtocolError
			expectedKind := "malformed_evidence"
			if tc.raw == `{"script_path":false}` || tc.raw == `{"script_path":"x","args":false}` || tc.raw == `{"script_path":"x","args":[1]}` {
				expectedKind = "strict_json_upgrade_required"
			}
			if !errors.As(err, &pe) || pe.Details["error_kind"] != expectedKind || g.calls != 0 {
				t.Fatalf("expected %s before Check; error=%v calls=%d", expectedKind, err, g.calls)
			}
		})
	}
	for _, entry := range gatecatalog.Entries {
		t.Run(entry.Name+"/valid", func(t *testing.T) {
			raw := `{}`
			if entry.Name == gatecatalog.ScriptRunner {
				raw = `{"script_path":"check"}`
			}
			g := &evidenceRecordingGate{name: entry.Name}
			params, _ := json.Marshal(gateEvaluateParams{GateName: entry.Name, EvidenceJSON: raw})
			_, err := evaluateGate(context.Background(), map[string]gate.Gate{entry.Name: g}, params)
			if err != nil || g.calls != 1 {
				t.Fatalf("valid control error=%v calls=%d", err, g.calls)
			}
		})
	}
}

type evidenceRunner struct {
	calls  int
	input  any
	result *gate.GateResult
}

func (r *evidenceRunner) RunLocal(_ context.Context, _ string, out gate.StageOutput) (*gate.GateResult, error) {
	r.calls++
	r.input = out.Data
	return r.result, nil
}
func TestRuntimeEvidenceFailure(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"null", "broken", `{"root":""}`} {
		t.Run(raw, func(t *testing.T) {
			r := &evidenceRunner{result: &gate.GateResult{Passed: true}}
			g := runtimeGateAdapter{name: gatecatalog.Verification, projectRoot: t.TempDir(), runner: r}
			_, err := g.Check(context.Background(), gate.StageOutput{Data: json.RawMessage(raw)})
			if err == nil || r.calls != 0 {
				t.Fatalf("invalid input reached runner: error=%v calls=%d", err, r.calls)
			}
		})
	}
	r := &evidenceRunner{}
	g := runtimeGateAdapter{name: gatecatalog.Verification, projectRoot: t.TempDir(), runner: r}
	if _, err := g.Check(context.Background(), gate.StageOutput{Data: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("nil runner result must not pass")
	}
}
func TestGateUnknownDiscriminator(t *testing.T) {
	t.Parallel()
	_, err := evaluateGate(context.Background(), map[string]gate.Gate{}, json.RawMessage(`{"gate_name":"missing","evidence_json":"{}"}`))
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Details["error_kind"] != "gate_not_found" {
		t.Fatalf("missing gate discriminator: %v", err)
	}
}
func TestScriptDiagnosticStreams(t *testing.T) {
	root := t.TempDir()
	t.Setenv(gateScriptRootEnv, root)
	path := filepath.Join(root, "check")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf debug\n"), 0700); err != nil {
		t.Fatal(err)
	}
	g := &scriptRunnerGate{}
	result, err := g.Check(context.Background(), gate.StageOutput{Data: scriptRunnerInput{ScriptPath: path}})
	if err != nil || result.Passed || len(result.Violations) != 1 || result.Violations[0].Type != "script_output_invalid" {
		t.Fatalf("unexpected result: %+v %v", result, err)
	}
	if d := result.Violations[0].Description; !strings.Contains(d, "stdout") || !strings.Contains(d, "stderr") {
		t.Fatalf("diagnostic lacks stdout/stderr repair guidance: %s", d)
	}
}

func TestRuntimeEvidenceReachesRunner(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{}`, `{"root":"/explicit","acceptance":"some criteria","task_id":"id","title":"title","description":"description"}`} {
		t.Run(raw, func(t *testing.T) {
			r := &evidenceRunner{result: &gate.GateResult{Passed: true}}
			g := runtimeGateAdapter{name: gatecatalog.AcceptanceCheck, projectRoot: "/default", runner: r}
			got, err := g.Check(context.Background(), gate.StageOutput{Data: json.RawMessage(raw)})
			if err != nil || !got.Passed || r.calls != 1 {
				t.Fatalf("result=%+v err=%v calls=%d", got, err, r.calls)
			}
			input := r.input.(coreworker.WorkflowGateInput)
			if raw == `{}` {
				if input.Root != "/default" {
					t.Fatal(input)
				}
			} else if input.Root != "/explicit" || input.Acceptance != "some criteria" || input.TaskID != "id" || input.Title != "title" || input.Description != "description" {
				t.Fatal(input)
			}
		})
	}
}

func TestRuntimeEvidenceUnknownField(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"extra":false}`} {
		err := validateGateEvidence(gatecatalog.Verification, []byte(raw))
		if err == nil || err.Error() != `unknown evidence field "extra"` {
			t.Fatalf("expected unknown evidence field, got %v", err)
		}
	}
}

// Marshal the producer type rather than maintaining a second workflow field list.
func TestCatalogWorkflowEvidence(t *testing.T) {
	t.Parallel()
	for _, entry := range gatecatalog.Entries {
		raw, _ := json.Marshal(entry)
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		var declaration struct {
			Conditional bool   `json:"binding_validation"`
			Supported   *bool  `json:"supported"`
			Reason      string `json:"reason"`
		}
		if err := json.Unmarshal(fields["worker_context"], &declaration); err != nil || declaration.Supported == nil {
			t.Errorf("catalog gate %s lacks explicit worker_context: %s", entry.Name, raw)
			continue
		}
		unsupported := entry.Name == gatecatalog.ScriptRunner || entry.Name == gatecatalog.StochasticEvidence || entry.Name == gatecatalog.PlanStructure || entry.Name == gatecatalog.DesignCompleteness
		if declaration.Conditional != (entry.Name == gatecatalog.ScriptRunner) || *declaration.Supported == unsupported || (unsupported && strings.TrimSpace(declaration.Reason) == "") {
			t.Errorf("wrong worker disposition for %s", entry.Name)
		}
	}
	input := coreworker.WorkflowGateInput{Root: t.TempDir(), TaskID: "task", Title: "title", Description: "description", Acceptance: "acceptance"}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range gatecatalog.Entries {
		t.Run(entry.Name, func(t *testing.T) {
			err := validateGateEvidence(entry.Name, raw)
			switch entry.Name {
			case gatecatalog.ScriptRunner:
				if err == nil || !strings.Contains(err.Error(), "provide script_path on the binding") || !strings.Contains(err.Error(), "worker supplies no script_path") {
					t.Fatalf("want explicit worker binding refusal, got %v", err)
				}
			case gatecatalog.DocsCurrent, gatecatalog.Verification, gatecatalog.AcceptanceCheck, gatecatalog.PlanStructure, gatecatalog.DesignCompleteness, gatecatalog.StochasticEvidence:
				if err != nil {
					t.Fatalf("producer context rejected: %v", err)
				}
			default:
				t.Fatalf("catalog gate %q needs an explicit workflow evidence disposition", entry.Name)
			}
			if entry.Name == gatecatalog.StochasticEvidence {
				result, err := localGateRegistry[entry.Name].Check(context.Background(), gate.StageOutput{Data: json.RawMessage(raw)})
				if err != nil || result.Passed || len(result.Violations) != 1 || result.Violations[0].Type != "missing_evidence" || !strings.Contains(result.Violations[0].Description, "workflow context carries no evidence string") {
					t.Fatalf("want explicit missing evidence finding, got %+v, %v", result, err)
				}
			}
			if entry.Name == gatecatalog.PlanStructure || entry.Name == gatecatalog.DesignCompleteness {
				result, err := localGateRegistry[entry.Name].Check(context.Background(), gate.StageOutput{Data: json.RawMessage(raw)})
				if err != nil || result.Passed || len(result.Violations) == 0 {
					t.Fatalf("missing document must remain rejected: %+v %v", result, err)
				}
			}
		})
	}
	var extended map[string]any
	if err := json.Unmarshal(raw, &extended); err != nil {
		t.Fatal(err)
	}
	extended["script_path"] = "check"
	extended["args"] = []string{"--check"}
	script, err := json.Marshal(extended)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateGateEvidence(gatecatalog.ScriptRunner, script); err != nil {
		t.Errorf("script plus standard context rejected: %v", err)
	}
	extended["typo"] = "unknown"
	script, err = json.Marshal(extended)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateGateEvidence(gatecatalog.ScriptRunner, script); err == nil {
		t.Error("truly unknown script field accepted")
	}
}

func TestStandardWorkflowEvidenceValidation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{gatecatalog.DocsCurrent, gatecatalog.Verification, gatecatalog.AcceptanceCheck, gatecatalog.ScriptRunner} {
		for _, field := range []string{"root", "task_id", "title", "description", "acceptance"} {
			for _, value := range []string{"null", "false", "42", "[]", "{}"} {
				t.Run(name+"/"+field+"/"+value, func(t *testing.T) {
					raw := `{"script_path":"check","` + field + `":` + value + `}`
					if name != gatecatalog.ScriptRunner {
						raw = `{"` + field + `":` + value + `}`
					}
					if err := validateGateEvidence(name, []byte(raw)); err == nil {
						t.Fatalf("invalid context accepted: %s", raw)
					}
				})
			}
		}
	}
}

func TestTypedWorkflowEvidenceValidation(t *testing.T) {
	t.Parallel()
	for _, data := range []any{coreworker.WorkflowGateInput{Root: " "}, &coreworker.WorkflowGateInput{Root: " "}, (*coreworker.WorkflowGateInput)(nil)} {
		runner := &evidenceRunner{result: &gate.GateResult{Passed: true}}
		adapter := runtimeGateAdapter{name: gatecatalog.Verification, projectRoot: t.TempDir(), runner: runner}
		if _, err := adapter.Check(context.Background(), gate.StageOutput{Data: data}); err == nil || runner.calls != 0 {
			t.Fatalf("typed invalid input reached runner: %T err=%v calls=%d", data, err, runner.calls)
		}
	}
}

func TestWorkflowTransitionRegistryOmittedEvidence(t *testing.T) {
	for _, name := range []string{gatecatalog.Verification, gatecatalog.AcceptanceCheck} {
		for _, tc := range []struct {
			name string
			data any
		}{
			{"nil", nil},
			{"protocol_null", json.RawMessage(`null`)},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				registry := buildGateRegistry(testGateRootContext(t, root), nil)
				// Use the same registry and transition runner as workflows.transition.
				// Stub only repository commands to observe the adapter's typed input.
				runner := &evidenceRunner{result: &gate.GateResult{Passed: true, GateName: name}}
				registry[name].(*runtimeGateAdapter).runner = runner
				definition, err := process.ParseProcessYAML([]byte(fmt.Sprintf(`process: {name: omitted-context}
initial: pending
states:
 - {name: pending}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: pending, to: [done]}
gates: {%s: {}}
gate_bindings:
 - {transition: {from: pending, to: done}, gate: %s, auto: true}
`, name, name)))
				if err != nil {
					t.Fatal(err)
				}
				gates := make(map[string]transition.GateFunc, len(registry))
				for name, impl := range registry {
					gates[name] = impl.Check
				}
				result, err := transition.Run(context.Background(), definition, "pending", "done", gate.StageOutput{Data: tc.data}, gates)
				if tc.data != nil {
					var pe *transport.ProtocolError
					if !errors.As(err, &pe) || pe.Details["error_kind"] != "malformed_evidence" || runner.calls != 0 {
						t.Fatalf("protocol null must be refused before runner: err=%v calls=%d", err, runner.calls)
					}
					return
				}
				if err != nil {
					t.Fatalf("omitted in-process context must reach runner: %v", err)
				}
				if !result.Accepted || runner.calls != 1 || runner.input != (coreworker.WorkflowGateInput{Root: root}) {
					t.Fatalf("want project-root context and evaluated pass: result=%+v calls=%d input=%+v", result, runner.calls, runner.input)
				}
			})
		}
	}
}

func TestEvidenceJSONFieldsTypeValidation(t *testing.T) {
	t.Parallel()
	type evidence struct {
		Value   string `json:"value,omitempty"`
		Ignored string `json:"-"`
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[evidence](), reflect.TypeFor[*evidence]()} {
		t.Run(typ.String(), func(t *testing.T) {
			if got := evidenceJSONFields(typ); !reflect.DeepEqual(got, map[string]bool{"value": true}) {
				t.Fatalf("fields=%v", got)
			}
		})
	}
	for _, typ := range []reflect.Type{nil, reflect.TypeFor[int](), reflect.TypeFor[*int](), reflect.TypeFor[[]string](), reflect.TypeFor[map[string]string](), reflect.TypeFor[any]()} {
		t.Run(fmt.Sprint(typ), func(t *testing.T) {
			defer func() {
				if got := recover(); got == nil || !strings.Contains(fmt.Sprint(got), "evidenceJSONFields requires a struct type") {
					t.Fatalf("want explicit programming error for %v, got %v", typ, got)
				}
			}()
			evidenceJSONFields(typ)
		})
	}
}
