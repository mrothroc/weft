//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

type diagnosticPolicy struct{ cliRangePolicy }

func (diagnosticPolicy) ResolveWorkflowStartState(_ context.Context, r dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return dispatch.WorkflowStartStateAnswer{StartState: "first", ProcessName: "cli-fixture", Source: "recorded_state"}, nil
}

func TestDispatchRefusalDiagnostics(t *testing.T) {
	const providerMessage = "ad hoc reference refused"
	for _, mode := range []string{
		"cli-scope", "json-scope", "mcp-scope", "cli-reserve", "cli-reserve-expired",
		"cli-state", "json-state", "cli-reason-state", "json-reason-state", "mcp-state",
		"cli-state-missing", "cli-state-transport", "cli-state-invalid",
	} {
		t.Run(mode, func(t *testing.T) {
			providerKind := "adhoc_reference_provider_unavailable"
			if mode == "cli-reserve-expired" {
				providerKind = "adhoc_reference_expired"
			}
			reason := "report_refused"
			if strings.Contains(mode, "-reason-") {
				reason = `phase "next" must be numeric`
			}
			unavailable := strings.HasPrefix(mode, "cli-state-")
			root, engine, gates, a, deps := cliWorkflowFixture(t)
			scope := daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "ns", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}
			var calls, effectKinds []string
			provider := adhocpolicy.New(scope, func(_ context.Context, p daemonproto.AdhocEffectParams) (string, error) {
				effectKinds = append(effectKinds, p.Operation.Kind)
				switch p.Operation.Kind {
				case "reserve":
					return "reserved", nil
				case "state":
					return "", errors.New(reason)
				case "fail":
					return "closing", nil
				case "release":
					return "closed", nil
				default:
					return "active", nil
				}
			})
			a.TaskOwner = "fixture"
			a.ReferenceBootstrap = func(ctx context.Context, s *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
				return s.ReferenceBootstrap(ctx, a.TaskOwner)
			}
			a.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				calls = append(calls, method)
				if (method == daemonproto.MethodTaskAdhocScope && strings.HasSuffix(mode, "-scope")) || (method == daemonproto.MethodTaskAdhocReserve && strings.HasPrefix(mode, "cli-reserve")) {
					return daemonproto.DecodeDaemonResponse(method, &transport.Response{Error: &transport.ProtocolError{Code: "CONFLICT", Message: providerMessage, Details: map[string]any{"error_kind": providerKind, "fixture": "scope-record-missing"}}})
				}
				if unavailable && method == daemonproto.MethodTaskAdhocApply {
					request, err := daemonproto.DecodeAdhocEffectRequest(method, raw)
					if err != nil {
						return nil, err
					}
					if request.Operation.Kind == "state" {
						if mode == "cli-state-transport" {
							return nil, errors.New("connection lost: report_refused")
						}
						if mode == "cli-state-invalid" {
							receipt, err := daemonproto.NewAdhocEffectReceipt(request, "refused", "")
							if err != nil {
								return nil, err
							}
							return json.Marshal(daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt})
						}
						return json.RawMessage(`{}`), nil
					}
				}
				return provider.Call(ctx, method, raw)
			}
			policy := diagnosticPolicy{}
			deps.DispatchDeps = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}
			deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
				return dispatch.PrerequisiteResult{MayBegin: true}, nil
			}
			deps.WorkflowStartStateResolver = policy
			tool := mcp.NewDaemonToolWithDeps(nil, deps)
			var shown string
			if strings.HasPrefix(mode, "mcp-") {
				var req gomcp.CallToolRequest
				req.Params.Name = "daemon"
				req.Params.Arguments = map[string]any{"action": "enqueue", "placement": "adhoc", "executor": "fixture", "task_id": "task", "workflow": "cli-fixture", "root": root}
				result, err := tool.Handle(t.Context(), req)
				if err != nil || result == nil || !result.IsError {
					t.Fatalf("result=%+v error=%v", result, err)
				}
				line := result.Content[0].(gomcp.TextContent).Text
				t.Logf("MCP IsError=%t result=%s", result.IsError, line)
				if mode == "mcp-state" {
					var response mcp.AdhocDispatchResult
					if err := json.Unmarshal([]byte(line), &response); err != nil || response.Status != "refused" || response.ExitCode != 2 || response.AdhocDiagnostic == nil || !strings.Contains(response.NextStep, recoveryHeading) {
						t.Errorf("MCP state refusal: %s", line)
					}
				} else {
					checkPublicDispatchJSON(t, line, providerKind, providerMessage)
					if !strings.Contains(line, "CONFLICT: "+providerMessage) {
						t.Error("MCP error string lost the provider refusal")
					}
				}
			} else {
				setDispatchParityCLI(t, tool)
				var out bytes.Buffer
				tasksDispatchCmd.SetOut(&out)
				args := []string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "cli-fixture", "--root", root}
				if strings.HasPrefix(mode, "json-") {
					args = append(args, "--output-format", "json")
				}
				tasksDispatchCmd.SetArgs(args)
				err := tasksDispatchCmd.Execute()
				shown = out.String()
				if mode == "cli-reserve-expired" {
					var recovery *taskcoord.TaskBindingRecoveryError
					if errors.As(err, &recovery) {
						t.Fatalf("definite reserve refusal entered recovery: %v", err)
					}
				}
				var exit *DispatchExitError
				if !errors.As(err, &exit) {
					t.Fatalf("error=%v output=%s", err, out.String())
				}
				t.Logf("CLI exit=%d output=%s error=%v", exit.Code, out.String(), err)
				if strings.HasPrefix(mode, "json-") && !json.Valid(out.Bytes()) {
					t.Errorf("expected one JSON object: %s", &out)
				}
				if unavailable {
					var report *executor.ProgressReportError
					if !errors.As(err, &report) || report.Outcome != executor.ProgressReportUnavailable || exit.Outcome != "delivery_unconfirmed" || exit.Code != 8 || engine.calls != 0 || gates.calls != 0 {
						t.Errorf("lost reply: %+v", exit)
					}
					if !strings.Contains(out.String(), "PROGRESS_REPORT_UNAVAILABLE") || strings.Contains(out.String(), "PROGRESS_REPORT_REFUSED") ||
						!strings.Contains(out.String(), "retained_workspaces") {
						t.Errorf("missing acknowledgment or retained workspace classified incorrectly: %s", &out)
					}
				} else if strings.HasSuffix(mode, "-state") {
					var report *executor.ProgressReportError
					if !errors.As(err, &report) || report.Outcome != executor.ProgressReportRefused || !strings.Contains(err.Error(), "PROGRESS_REPORT_REFUSED") {
						t.Errorf("state receipt classified incorrectly: %v", err)
					}
					checkStateRefusal(t, exit, shown, reason, strings.HasPrefix(mode, "json-"))
					if strings.Join(effectKinds, ",") != "reserve,activate,state,fail,release" || gates.calls != 0 ||
						engine.calls != 0 || strings.Contains(out.String(), "retained_workspaces") {
						t.Errorf("refused state should cause one Fail, without engine launch or retained workspace: %v", effectKinds)
					}
				} else {
					if mode == "json-scope" {
						checkPublicDispatchJSON(t, shown, providerKind, providerMessage)
					} else {
						for _, want := range []string{`error_kind="` + providerKind + `"`, `code="CONFLICT"`, `message="` + providerMessage + `"`, "scope-record-missing", "cause=", "next_step="} {
							if !strings.Contains(shown, want) {
								t.Errorf("CLI result missing %q", want)
							}
						}
					}
					if strings.HasSuffix(mode, "-scope") && strings.Contains(shown, "recover-binding") {
						t.Error("scope refusal before binding reported a retained binding")
					}
					if strings.HasPrefix(mode, "cli-reserve") && strings.Contains(shown, "recover-binding") {
						t.Error("closed binding reported retained")
					}
				}
			}
			db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if strings.HasSuffix(mode, "-scope") {
				var bindings, refs, drains int
				if err := db.QueryRow("SELECT (SELECT count(*) FROM adhoc_task_bindings),(SELECT count(*) FROM adhoc_issued_references),(SELECT count(*) FROM adhoc_execution_drains)").Scan(&bindings, &refs, &drains); err != nil {
					t.Fatal(err)
				}
				if bindings != 0 || refs != 0 || drains != 0 || engine.calls != 0 {
					t.Fatalf("scope refusal before binding persisted state: bindings=%d refs=%d drains=%d launches=%d", bindings, refs, drains, engine.calls)
				}
				return
			}
			var id, phase, state string
			var absent bool
			var refs, drains int
			err = db.QueryRow("SELECT binding_id,phase,state,guard_absent, (SELECT count(*) FROM adhoc_issued_references), (SELECT count(*) FROM adhoc_execution_drains) FROM adhoc_task_bindings JOIN adhoc_grants USING(lease_token) JOIN adhoc_binding_epochs USING(binding_id)").Scan(&id, &phase, &state, &absent, &refs, &drains)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("phase=%s grant=%s guard_absent=%t issued=%d drains=%d launches=%d calls=%v", phase, state, absent, refs, drains, engine.calls, calls)
			if strings.HasSuffix(mode, "-state") && (phase != "closed" || state != "revoked" || !absent || drains != 0) {
				t.Error("confirmed refusal left an unsettled binding")
			}
			if unavailable && (absent || phase == "closed" || !strings.Contains(shown, "recover-binding")) {
				t.Error("missing receipt lost binding recovery")
			}
			if mode == "cli-reserve-expired" && (phase != "closed" || state != "revoked" || !absent || refs != 1 || drains != 0 || engine.calls != 0) {
				t.Fatal("reserve refusal did not close the binding before any engine launch")
			}
		})
	}
}

const recoveryHeading = "After an interrupted or failed ad hoc run"

func checkStateRefusal(t *testing.T, exit *DispatchExitError, shown, reason string, asJSON bool) {
	t.Helper()
	var delivery *executor.SinkDeliveryError
	var report *executor.ProgressReportError
	if !errors.As(exit, &delivery) || delivery.Kind != "state_ack" || !errors.As(delivery.Err, &report) || report.Outcome != executor.ProgressReportRefused {
		t.Fatalf("lost state refusal: %v", exit)
	}
	if exit.Outcome != "refused" || exit.Code != 2 || strings.Contains(shown, "PROGRESS_REPORT_UNAVAILABLE") {
		t.Errorf("got %s/%d, want refused/2", exit.Outcome, exit.Code)
	}
	if reason == "report_refused" {
		reason = "without a specific reason"
	}
	if asJSON {
		var v struct {
			dispatch.AdhocDiagnostic
			Outcome  string `json:"outcome"`
			ExitCode int    `json:"exit_code"`
			Terminal string `json:"provider_terminal"`
			Report   string `json:"report_kind"`
		}
		if err := json.Unmarshal([]byte(shown), &v); err != nil || v.Outcome != "refused" || v.ExitCode != 2 || v.Terminal != "confirmed" || v.Report != "fail" || v.ErrorKind != "PROGRESS_REPORT_REFUSED" || !strings.Contains(v.Message, reason) {
			t.Errorf("wrong JSON state refusal: %s", shown)
		}
		shown = v.NextStep
	} else if strings.Count(shown, "outcome=refused exit_code=2") != 1 || !strings.Contains(shown, `error_kind="PROGRESS_REPORT_REFUSED"`) || !strings.Contains(shown, strings.Trim(strconv.Quote(reason), `"`)) {
		t.Errorf("wrong text state refusal: %s", shown)
	}
	for _, want := range []string{recoveryHeading, "weft docs get --topic multi-executor", "weft workspace recovery-list"} {
		if !strings.Contains(shown, want) {
			t.Errorf("missing recovery step %q", want)
		}
	}
}

func checkPublicDispatchJSON(t *testing.T, raw, kind, message string) {
	t.Helper()
	var report dispatch.AdhocDiagnostic
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatalf("invalid dispatch JSON: %v", err)
	}
	if report.ErrorKind != kind || report.Code != "CONFLICT" || report.Message != message ||
		report.Details["fixture"] != "scope-record-missing" || report.Cause == "" || report.NextStep == "" {
		t.Errorf("incomplete public dispatch diagnostic: %+v", report)
	}
	// The dispatch outcome is a host-owned object: no serving-plugin _meta.
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &top); err != nil {
		t.Fatalf("invalid dispatch JSON: %v", err)
	}
	if _, ok := top["_meta"]; ok {
		t.Errorf("host-owned dispatch JSON carries a top-level _meta: %s", raw)
	}
}

func TestDispatchAuthorityRootRefusalDiagnostics(t *testing.T) {
	root, engine, _, a, deps := cliWorkflowFixture(t)
	layout, err := a.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	if _, err := journal.EnrollAdhocAuthority(t.Context(), layout, a.RuntimeInputs, false); err != nil {
		t.Fatal(err)
	}
	recorded, ok, err := journal.RecordedAuthorityRoot(t.Context())
	if err != nil || !ok {
		t.Fatalf("enrollment did not record the root: %v", err)
	}
	wrong := filepath.Join(t.TempDir(), "wrong")
	if err := os.Mkdir(wrong, 0700); err != nil {
		t.Fatal(err)
	}
	a.RuntimeInputs.AuthorityDir = wrong
	installCLIFixtureTool(t, deps)
	cmd := newTasksDispatchCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--prompt", "fixture", "--placement", "adhoc", "--executor", "fixture", "--force", "--root", root})
	err = cmd.ExecuteContext(t.Context())
	var exit *DispatchExitError
	if !errors.As(err, &exit) || exit.Code != 2 || engine.calls != 0 ||
		!strings.Contains(out.String(), "adhoc_reference_journal_rollback") ||
		!strings.Contains(out.String(), "Set WEFT_ADHOC_AUTHORITY_ROOT to "+recorded) {
		t.Fatalf("missing safe authority-root advice: %v, %s", err, &out)
	}
	t.Log(out.String())
}
