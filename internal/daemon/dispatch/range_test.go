package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type rangeWithoutProjectWorkflow struct{ resumedPolicy }

func (rangeWithoutProjectWorkflow) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "", nil
}

func TestAdhocRangeAdmissionBeforeEffects(t *testing.T) {
	for _, tc := range []struct {
		name, token, current, reason                  string
		absent, active, disconnected, force, protocol bool
		response                                      string
	}{
		{name: "current mismatch", token: "first..done", current: "resumed", reason: "RANGE_START_MISMATCH"},
		{name: "active-file alias", token: "design..done", reason: "RANGE_ENDPOINT_UNKNOWN", active: true},
		{name: "noncontiguous", token: "resumed..side", reason: "RANGE_NOT_CONTIGUOUS", disconnected: true},
		{name: "alias", token: "design..done", reason: "RANGE_ENDPOINT_UNKNOWN"},
		{name: "inverted", token: "resumed..first", reason: "RANGE_INVERTED"},
		{name: "single", token: "first", reason: "RANGE_SYNTAX_INVALID"},
		{name: "empty entry", token: "..done", reason: "RANGE_SYNTAX_INVALID"},
		{name: "empty end", token: "first..", reason: "RANGE_SYNTAX_INVALID"},
		{name: "same", token: "first..first", reason: "RANGE_SAME_ENDPOINT"},
		{name: "provider absent", token: "first..done", current: "first", absent: true, reason: "RANGE_POSITION_UNAVAILABLE"},
		{name: "absence kind", token: "first..done", current: "first", response: "absent-kind", reason: "RANGE_POSITION_UNAVAILABLE"},
		{name: "task not found is not method absence", token: "first..done", current: "first", response: "not-found", reason: "NOT_FOUND", protocol: true},
		{name: "malformed position", token: "first..done", response: "malformed", reason: "INVALID_PARAMS", protocol: true},
		{name: "foreign task", token: "first..done", current: "first", response: "task", reason: "RANGE_POSITION_UNAVAILABLE"},
		{name: "foreign store", token: "first..done", current: "first", response: "store", reason: "RANGE_POSITION_UNAVAILABLE"},
		{name: "foreign process", token: "first..done", current: "first", response: "process", reason: "RANGE_POSITION_UNAVAILABLE"},
		{name: "foreign definition", token: "first..done", current: "first", response: "definition", reason: "RANGE_POSITION_UNAVAILABLE"},
		{name: "force without workflow", token: "first..done", force: true, reason: "dispatch_workflow_required"},
		{name: "accepted", token: "resumed..done", current: "resumed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			workflow := resumedWorkflow
			if tc.disconnected {
				workflow = strings.ReplaceAll(workflow, "to: [resumed]", "to: [resumed, side]")
				workflow = strings.ReplaceAll(workflow, " - {name: done,", " - {name: side, executor_action: transform}\n - {name: done,")
				workflow += "\n - {from: side, to: [done]}\n"
			}
			if tc.active {
				if err = os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
					t.Fatal(err)
				}
			}
			providerWorkflow := workflow
			if tc.active {
				providerWorkflow = strings.ReplaceAll(workflow, "first", "provider_first")
			}
			resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"fixture": []byte(providerWorkflow)}))
			if err != nil {
				t.Fatal(err)
			}
			def, err := process.ParseProcessYAML([]byte(workflow))
			if err != nil {
				t.Fatal(err)
			}
			fingerprint, err := daemonproto.WorkflowDefinitionFingerprint(def)
			if err != nil {
				t.Fatal(err)
			}
			policy := resumedPolicy{}
			deps := Deps{ProjectRoot: root, ProcessResolver: resolver, Hydration: &DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}, WorkflowStartStateResolver: policy, PrerequisitePolicy: func(context.Context, DispatchTask, bool) (PrerequisiteResult, error) {
				return PrerequisiteResult{MayBegin: true}, nil
			}, Adhoc: &AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: resumedCapabilities{}, TaskOwner: "fixture", EngineFactory: func(string) (executor.RuntimeEngine, error) {
				t.Fatal("engine before admission")
				return nil, errors.New("unexpected")
			}}}
			positionTime := time.Now().UTC()
			deps.Adhoc.TaskCall = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				switch method {
				case daemonproto.MethodTaskAdhocContract:
					return json.Marshal(daemonproto.NewAdhocContractResult(daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}, strings.Repeat("A", 43)))
				case daemonproto.MethodTaskRangePosition:
					if tc.absent {
						return nil, daemonproto.Error("METHOD_NOT_FOUND", "method absent")
					}
					if _, e := daemonproto.DecodeTaskRangePositionParams(raw); e != nil {
						t.Fatal(e)
					}
					position := daemonproto.TaskRangePosition{Version: 1, TaskID: "task", StoreID: "store", Status: "opaque", RecordedState: &tc.current, UpdatedAt: positionTime, ProcessName: "fixture", DefinitionFingerprint: fingerprint, ReceiptID: "receipt"}
					switch tc.response {
					case "absent-kind":
						return nil, daemonproto.ErrorWithKind("NOT_FOUND", "method absent", daemonproto.ErrorKindMethodNotFound)
					case "not-found":
						return nil, daemonproto.Error("NOT_FOUND", "task missing")
					case "malformed":
						return json.RawMessage(`{}`), nil
					case "task":
						position.TaskID = "foreign"
					case "store":
						position.StoreID = "foreign"
					case "process":
						position.ProcessName = "foreign"
					case "definition":
						position.DefinitionFingerprint = "foreign"
					}
					return json.Marshal(position)
				default:
					t.Fatalf("effect before preparation: %s", method)
					return nil, nil
				}
			}
			// The same pure provider mapping used by preparation must see the recorded state.
			deps.WorkflowStartStateResolver = rangeStartResolver{current: tc.current}
			if tc.force {
				deps.Hydration.Lifecycle = rangeWithoutProjectWorkflow{policy}
			}
			input := DispatchInput{Placement: "adhoc", EnqueueInput: EnqueueInput{TaskID: "task", Executor: "fixture", Force: tc.force, AdmissionKey: "producer-one"}}
			parts := strings.Split(tc.token, "..")
			if len(parts) == 2 {
				input.StageRange = &worker.WorkflowRange{Entry: parts[0], End: parts[1]}
			} else {
				input.StageRange = &worker.WorkflowRange{Entry: tc.token}
			}
			p, err := NewService(deps).PrepareDispatch(t.Context(), input, ConfigSnapshot{})
			if tc.reason != "" {
				if tc.force {
					var refusal *WorkflowRequiredError
					if !errors.As(err, &refusal) || refusal.Reason() != tc.reason {
						t.Fatalf("got %v; want %s", err, tc.reason)
					}
					if _, e := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !errors.Is(e, os.ErrNotExist) {
						t.Fatalf("missing workflow admitted effects: %v", e)
					}
					return
				}
				if tc.protocol {
					var pe *transport.ProtocolError
					if !errors.As(err, &pe) || pe.Code != tc.reason {
						t.Fatalf("got %v; want protocol %s", err, tc.reason)
					}
					if _, e := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !errors.Is(e, os.ErrNotExist) {
						t.Fatalf("invalid provider answer admitted effects: %v", e)
					}
					return
				}
				var r *worker.RangeError
				if !errors.As(err, &r) || r.Reason != tc.reason {
					t.Fatalf("got %v; want %s", err, tc.reason)
				}
				if tc.reason == "RANGE_START_MISMATCH" && (!strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "resumed")) {
					t.Fatalf("missing both states: %v", err)
				}
				if tc.reason == "RANGE_ENDPOINT_UNKNOWN" && (!strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "done") || !strings.Contains(err.Error(), "fixture") || strings.Contains(err.Error(), "provider_first")) {
					t.Fatalf("missing valid states: %v", err)
				}
				if _, e := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !errors.Is(e, os.ErrNotExist) {
					t.Fatalf("preflight wrote lease/admission database: %v", e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.rangePlan == nil || p.workflow.StartState != "resumed" {
				t.Fatal("range or start was not frozen")
			}
			if !strings.Contains(string(p.admission.FrozenRequest), `"Entry":"resumed"`) {
				t.Fatal("range absent from admission")
			}
			t.Run("producer keys excluded from digest", func(t *testing.T) {
				input.AdmissionKey = "producer-two"
				second, err := NewService(deps).PrepareDispatch(t.Context(), input, ConfigSnapshot{})
				if err != nil {
					t.Fatal(err)
				}
				if p.admission.Digest != second.admission.Digest {
					t.Fatal("producer scoping key changed the ranged input digest")
				}
				if p.admission.Key != "producer-one" || second.admission.Key != "producer-two" || p.admission.Run.RunID == second.admission.Run.RunID {
					t.Fatal("producer keys no longer scope distinct requests")
				}
				if p.input.AdmissionKey != "producer-one" || second.input.AdmissionKey != "producer-two" {
					t.Fatal("digest sanitization changed the frozen producer key")
				}
			})
			input.StageRange.Entry = "caller-mutated"
			if p.input.StageRange.Entry != "resumed" {
				t.Fatal("caller changed frozen range")
			}
			if err = os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte("malformed"), 0600); err != nil {
				t.Fatal(err)
			}
			if p.workflow.ProcessYAML != workflow {
				t.Fatal("frozen workflow changed after admission")
			}
		})
	}
}

type rangeStartResolver struct{ current string }

func (r rangeStartResolver) ResolveWorkflowStartState(_ context.Context, p WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
	if p.RecordedState == nil || *p.RecordedState != r.current {
		return WorkflowStartStateAnswer{}, errors.New("position not supplied to plugin mapping")
	}
	return WorkflowStartStateAnswer{StartState: r.current, ProcessName: "fixture", Source: "recorded_state"}, nil
}

func TestRangeScopesRefusedBeforeCapabilities(t *testing.T) {
	for _, tc := range []struct{ placement, task, reason string }{
		{"pool", "task", "RANGE_PLACEMENT_UNSUPPORTED"},
		{"adhoc", "", "RANGE_TASK_REQUIRED"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			_, err := NewService(Deps{}).PrepareDispatch(t.Context(), DispatchInput{Placement: tc.placement, EnqueueInput: EnqueueInput{TaskID: tc.task}, StageRange: &worker.WorkflowRange{Entry: "alpha", End: "beta"}}, ConfigSnapshot{})
			var r *worker.RangeError
			if !errors.As(err, &r) || r.Reason != tc.reason {
				t.Fatalf("got %v; want %s before any dependency", err, tc.reason)
			}
		})
	}
}

func TestRangePositionRestartLatchPrecedesMethodAbsence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	latch := &rangeRestartLatch{}
	absence := daemonproto.ErrorWithKind("NOT_FOUND", "method absent", daemonproto.ErrorKindMethodNotFound)
	original := errors.Join(latch, absence)
	p := &PreparedDispatch{
		input:    DispatchInput{StageRange: &worker.WorkflowRange{Entry: "first", End: "done"}, EnqueueInput: EnqueueInput{TaskID: "task"}},
		workflow: &executor.WorkflowSpec{ProcessYAML: resumedWorkflow},
		service:  NewService(Deps{Adhoc: &AdhocDeps{RuntimeInputs: runtimepath.Capture(), TaskCall: func(context.Context, string, json.RawMessage) (json.RawMessage, error) { return nil, original }}}),
	}
	_, err := p.prepareRange(t.Context())
	if !errors.Is(err, latch) || err != original {
		t.Fatalf("owner restart latch masked by optional capability refusal: %v", err)
	}
}

type rangeRestartLatch struct{}

func (*rangeRestartLatch) Error() string               { return "daemon owner restart required" }
func (*rangeRestartLatch) DaemonRestartRequired() bool { return true }
