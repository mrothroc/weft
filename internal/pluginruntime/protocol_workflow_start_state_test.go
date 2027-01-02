package pluginruntime

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestNewProtocolWorkflowStartStateResolver_NilRouter(t *testing.T) {
	if NewProtocolWorkflowStartStateResolver(nil) != nil {
		t.Fatal("NewProtocolWorkflowStartStateResolver(nil) returned non-nil; a nil router means there is no way to ask")
	}
}

// TestWorkflowStartStateResolver_Mapped proves the happy path decodes the wire
// result into the neutral answer.
func TestWorkflowStartStateResolver_Mapped(t *testing.T) {
	router, transport := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		if req.Method != daemonproto.MethodWorkflowStartState {
			t.Errorf("method = %q, want %q", req.Method, daemonproto.MethodWorkflowStartState)
		}
		return marshalTestResult(t, daemonproto.WorkflowStartStateResult{
			StartState: "working",
			Source:     daemonproto.WorkflowStartSourceStatusMatch,
		}), nil, nil
	})

	resolver := NewProtocolWorkflowStartStateResolver(router)
	status := "in_progress"
	answer, err := resolver.ResolveWorkflowStartState(t.Context(), mcp.WorkflowStartStateRequest{
		TaskID: "task-1",
		Status: &status,
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if answer.StartState != "working" || answer.Source != daemonproto.WorkflowStartSourceStatusMatch {
		t.Fatalf("answer = %+v", answer)
	}

	// The params must carry status as a present string, so the plugin can tell
	// "an empty status" from "no status at all".
	var sent daemonproto.WorkflowStartStateParams
	decodeTestParams(t, transport.seen[0], &sent)
	if sent.TaskID != "task-1" || sent.Status == nil || *sent.Status != "in_progress" {
		t.Fatalf("sent params = %+v (status pointer must be present)", sent)
	}
	if sent.RecordedState != nil {
		t.Fatalf("recorded_state must be absent on the enqueue path, got %q", *sent.RecordedState)
	}
}

// TestWorkflowStartStateResolver_AbsentVsEmptyStatus proves the host does not
// collapse "no status" into "empty status" on the wire: the two encode
// differently and the plugin answers differently (ADR 0015).
func TestWorkflowStartStateResolver_AbsentVsEmptyStatus(t *testing.T) {
	router, transport := newProtocolTestRouter(t, "daemon", func(*plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		return marshalTestResult(t, daemonproto.WorkflowStartStateResult{
			StartState: "initial",
			Source:     daemonproto.WorkflowStartSourceInitial,
		}), nil, nil
	})
	resolver := NewProtocolWorkflowStartStateResolver(router)

	// Absent status -> `"status":null`.
	if _, err := resolver.ResolveWorkflowStartState(t.Context(), mcp.WorkflowStartStateRequest{TaskID: "t"}); err != nil {
		t.Fatalf("resolve absent: %v", err)
	}
	if got := string(transport.seen[0].Params); !strings.Contains(got, `"status":null`) {
		t.Fatalf("absent status params = %s, want explicit null", got)
	}

	// Present-but-empty status -> `"status":""`.
	empty := ""
	if _, err := resolver.ResolveWorkflowStartState(t.Context(), mcp.WorkflowStartStateRequest{TaskID: "t", Status: &empty}); err != nil {
		t.Fatalf("resolve empty: %v", err)
	}
	if got := string(transport.seen[1].Params); !strings.Contains(got, `"status":""`) {
		t.Fatalf("empty status params = %s, want present empty string (distinct from null)", got)
	}
}

// TestWorkflowStartStateClassifier_FourOutcomes proves the four outcomes are
// distinguishable and that a bare NOT_FOUND is NOT mistaken for a missing
// method — this protocol also uses NOT_FOUND for a missing task.
func TestWorkflowStartStateClassifier_FourOutcomes(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		want  mcp.WorkflowStartStateOutcome
		known bool
	}{
		{
			name:  "declined",
			err:   daemonproto.ErrorWithKind(daemonproto.CodeWorkflowStartDeclined, "no", daemonproto.ErrorKindWorkflowStartDeclined),
			want:  mcp.WorkflowStartDeclined,
			known: true,
		},
		{
			name:  "not implemented",
			err:   daemonproto.ErrorWithKind(daemonproto.CodeWorkflowStartNotImplemented, "later", daemonproto.ErrorKindWorkflowStartNotImplemented),
			want:  mcp.WorkflowStartNotImplemented,
			known: true,
		},
		{
			name:  "method absent via error_kind",
			err:   daemonproto.ErrorWithKind(transport.ProtocolCodeNotFound, "no handler", daemonproto.ErrorKindMethodNotFound),
			want:  mcp.WorkflowStartMethodAbsent,
			known: true,
		},
		{
			name:  "method absent via METHOD_NOT_FOUND code",
			err:   daemonproto.Error("METHOD_NOT_FOUND", "no handler"),
			want:  mcp.WorkflowStartMethodAbsent,
			known: true,
		},
		{
			name:  "bare NOT_FOUND is not method absence",
			err:   daemonproto.Error(transport.ProtocolCodeNotFound, "task t not found"),
			want:  mcp.WorkflowStartMapped,
			known: false,
		},
		{
			name:  "non-protocol error is not classified",
			err:   errors.New("connection reset"),
			want:  mcp.WorkflowStartMapped,
			known: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, known := dispatch.ClassifyWorkflowStartStateError(tc.err)
			if got != tc.want || known != tc.known {
				t.Fatalf("classify = (%v, %v), want (%v, %v)", got, known, tc.want, tc.known)
			}
		})
	}
}

// TestWorkflowStartStateResolver_DetailsSurviveRouteComponent proves the routed
// protocol error still carries Details after passing through routeComponent.
// Before this task routeComponent flattened the error into a string and dropped
// Details, which would make method-absence indistinguishable from a missing
// task (ADR 0015).
func TestWorkflowStartStateResolver_DetailsSurviveRouteComponent(t *testing.T) {
	router, _ := newProtocolTestRouter(t, "daemon", func(*plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		return nil, daemonproto.ErrorWithKind(transport.ProtocolCodeNotFound, "no handler", daemonproto.ErrorKindMethodNotFound), nil
	})

	_, err := NewProtocolWorkflowStartStateResolver(router).ResolveWorkflowStartState(t.Context(), mcp.WorkflowStartStateRequest{TaskID: "t"})
	if err == nil {
		t.Fatal("expected an error")
	}
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("error %T does not unwrap to a protocol error (%v)", err, err)
	}
	if got := pe.Details[daemonproto.ErrorKindDetailKey]; got != daemonproto.ErrorKindMethodNotFound {
		t.Fatalf("Details[error_kind] = %v, want %q (Details must survive routeComponent)", got, daemonproto.ErrorKindMethodNotFound)
	}
	// The text keeps the long-standing shape so existing callers' messages do
	// not change.
	if !strings.Contains(err.Error(), "failed [NOT_FOUND]") || !strings.Contains(err.Error(), "no handler") {
		t.Fatalf("error text = %q, want the historical `failed [CODE]: message` shape", err.Error())
	}
}

// TestWorkflowStartStateResolver_EmptyStartStateRefused proves a successful
// response with an empty start_state is refused rather than passed on as an
// empty answer — the collapse that would make "not implemented" look like "no
// meaningful start state".
func TestWorkflowStartStateResolver_EmptyStartStateRefused(t *testing.T) {
	router, _ := newProtocolTestRouter(t, "daemon", func(*plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
		return marshalTestResult(t, daemonproto.WorkflowStartStateResult{}), nil, nil
	})

	_, err := NewProtocolWorkflowStartStateResolver(router).ResolveWorkflowStartState(t.Context(), mcp.WorkflowStartStateRequest{TaskID: "t"})
	if err == nil {
		t.Fatal("empty start_state must be refused, not returned as an answer")
	}
	if outcome, known := dispatch.ClassifyWorkflowStartStateError(err); !known || outcome != mcp.WorkflowStartDeclined {
		t.Fatalf("classify(empty) = (%v, %v), want (declined, true)", outcome, known)
	}
}

// TestWorkflowStartStateDisclosure_IsNotSilent proves the disclosure is
// non-empty for every non-mapped outcome: the refusal must be observable.
func TestWorkflowStartStateDisclosure_IsNotSilent(t *testing.T) {
	for _, outcome := range []mcp.WorkflowStartStateOutcome{
		mcp.WorkflowStartDeclined,
		mcp.WorkflowStartNotImplemented,
		mcp.WorkflowStartMethodAbsent,
		mcp.WorkflowStartResolverUnavailable,
	} {
		msg := mcp.WorkflowStartStateDisclosure(outcome, "task-9", errors.New("boom"))
		if strings.TrimSpace(msg) == "" {
			t.Fatalf("outcome %v produced no disclosure", outcome)
		}
		if !strings.Contains(msg, "task-9") {
			t.Fatalf("outcome %v disclosure %q does not name the task", outcome, msg)
		}
	}
}

func TestWorkflowStartStateResolver_PublicFailureKinds(t *testing.T) {
	for _, tc := range []struct {
		err     error
		outcome string
	}{
		{&daemonproto.WorkflowStartUnavailableError{Message: "temporary public diagnostic"}, "provider_unavailable"},
		{&daemonproto.WorkflowStartTaskNotFoundError{Message: "missing public diagnostic"}, "task_not_found"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			wire := daemonproto.EncodeWorkflowStartStateError(tc.err).(*transport.ProtocolError)
			status := "opaque"
			req := mcp.WorkflowStartStateRequest{TaskID: "task", Status: &status}
			router, sent := newProtocolTestRouter(t, "daemon", func(got *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
				if got.Method != daemonproto.MethodWorkflowStartState {
					t.Fatalf("method=%s want %s", got.Method, daemonproto.MethodWorkflowStartState)
				}
				return nil, wire, nil
			})
			_, err := NewProtocolWorkflowStartStateResolver(router).ResolveWorkflowStartState(t.Context(), req)
			outcome, known := dispatch.ClassifyWorkflowStartStateError(err)
			var preserved *transport.ProtocolError
			if !known || outcome.String() != tc.outcome || !errors.As(err, &preserved) || preserved.Details["error_kind"] != wire.Details["error_kind"] || len(sent.seen) != 1 {
				t.Fatalf("routed failure lost classification/evidence: %v outcome=%s calls=%d", err, outcome, len(sent.seen))
			}
		})
	}
}

func TestWorkflowStartAdhocEntryNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		declared, fresh bool
		echo            int
		fail            bool
	}{
		{"legacy", false, true, 0, false}, {"ordinary", true, false, 0, false}, {"checked", true, true, 1, false}, {"missing", true, true, 0, true}, {"wrong", true, true, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router, _ := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
				var p map[string]any
				if err := json.Unmarshal(req.Params, &p); err != nil {
					t.Fatal(err)
				}
				v, ok := p["adhoc_entry_version"]
				if ok != (tc.declared && tc.fresh) || ok && v != float64(1) {
					t.Fatalf("unexpected negotiation: %s", req.Params)
				}
				return marshalTestResult(t, daemonproto.WorkflowStartStateResult{ProcessName: "pipeline", StartState: "open", Source: "initial", AdhocEntryVersion: tc.echo}), nil, nil
			})
			if tc.declared {
				router.Manager().AllPlugins()[0].Discovered.Manifest.Components = plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: "daemon:adhoc-entry-v1"}}}})
				binding := router.Binding("daemon")
				router = plugin.NewPinnedComponentRouter(router, []plugin.ComponentBinding{binding}, func(string) error { return nil })
			}
			status := "pending"
			answer, err := NewProtocolWorkflowStartStateResolver(router).ResolveWorkflowStartState(t.Context(), dispatch.WorkflowStartStateRequest{TaskID: "item", Status: &status, FreshAdhoc: tc.fresh})
			if (err != nil) != tc.fail || err == nil && answer.StartState != "open" {
				t.Fatalf("answer=%+v err=%v", answer, err)
			}
		})
	}
}

func TestWorkflowStartRecoveryNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name              string
		enabled, declared bool
		echo              int
		fail              bool
	}{
		{"legacy", true, false, 0, false}, {"unselected", false, true, 0, false}, {"both", true, true, 1, false}, {"unsolicited", false, true, 1, true}, {"missing", true, true, 0, true}, {"unknown", true, true, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.enabled && tc.declared
			router, _ := newProtocolTestRouter(t, "daemon", func(req *plugin.Request) (json.RawMessage, *plugin.ProtocolError, error) {
				var p daemonproto.WorkflowStartStateParams
				if err := daemonproto.DecodeClosed(req.Params, &p); err != nil || (p.StageRecoveryVersion == 1) != want || p.AdhocEntryVersion != 1 {
					t.Fatalf("unexpected request %s: %v", req.Params, err)
				}
				return marshalTestResult(t, daemonproto.WorkflowStartStateResult{ProcessName: "pipeline", StartState: "open", Source: "initial", AdhocEntryVersion: 1, StageRecoveryVersion: tc.echo}), nil, nil
			})
			caps := []plugin.CapabilityDecl{{Name: daemonproto.AdhocEntryCapability}}
			if tc.declared {
				caps = append(caps, plugin.CapabilityDecl{Name: daemonproto.StageRecoveryCapability})
			}
			router.Manager().AllPlugins()[0].Discovered.Manifest.Components = plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: caps}})
			router = plugin.NewPinnedComponentRouter(router, []plugin.ComponentBinding{router.Binding("daemon")}, func(string) error { return nil })
			status := "pending"
			answer, err := NewProtocolWorkflowStartStateResolver(router).ResolveWorkflowStartState(t.Context(), dispatch.WorkflowStartStateRequest{TaskID: "item", Status: &status, FreshAdhoc: true, AllowRecovery: tc.enabled})
			if (err != nil) != tc.fail || err == nil && answer.RecoveryEnabled != want {
				t.Fatalf("answer %+v: %v", answer, err)
			}
		})
	}
}
