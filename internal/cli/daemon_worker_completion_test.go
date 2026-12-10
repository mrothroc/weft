package cli

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/plugin"
)

type completeTestTransport struct {
	progressWireTransport
	replies   []*plugin.ProtocolError
	params    [][]byte
	deadlines []time.Time
	methods   []string
}

func (p *completeTestTransport) Send(ctx context.Context, request *plugin.Request) (*plugin.Response, error) {
	p.params = append(p.params, bytes.Clone(request.Params))
	p.methods = append(p.methods, request.Method)
	deadline, _ := ctx.Deadline()
	p.deadlines = append(p.deadlines, deadline)
	if len(p.replies) == 0 {
		return nil, errors.New("unexpected completion replay")
	}
	reply := p.replies[0]
	p.replies = p.replies[1:]
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: request.RequestID, Error: reply}, nil
}

func TestEvidenceCompleteRetriesOnlyProvenResponses(t *testing.T) {
	refused := &plugin.ProtocolError{Code: "COMPLETE_DELIVERY", Details: map[string]any{"error_kind": "rejected", "reason": "invalid_evidence"}}
	transient := &plugin.ProtocolError{Code: "COMPLETE_DELIVERY", Details: map[string]any{"error_kind": "retry_unsubmitted"}}
	uncertain := &plugin.ProtocolError{Code: "COMPLETE_DELIVERY", Details: map[string]any{"error_kind": "retry_unknown"}}
	for _, tc := range []struct {
		name        string
		replies     []*plugin.ProtocolError
		unsubmitted bool
	}{
		{"refusal", []*plugin.ProtocolError{refused}, true},
		{"matching_text", []*plugin.ProtocolError{{Code: "INTERNAL", Message: refused.Error()}}, false},
		{"malformed", []*plugin.ProtocolError{{Code: "COMPLETE_DELIVERY", Details: map[string]any{"error_kind": "rejected", "reason": "unknown"}}}, false},
		{"transient_success", []*plugin.ProtocolError{transient, nil}, false},
		{"transient_refusal", []*plugin.ProtocolError{transient, refused}, true},
		{"transient_exhaustion", []*plugin.ProtocolError{transient, transient}, true},
		{"uncertain_refusal", []*plugin.ProtocolError{uncertain, refused}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := plugin.NewPluginManager()
			transport := &completeTestTransport{replies: tc.replies}
			pm.InsertTestPlugin("reporter", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "reporter"}, Source: plugin.SourceProject}, Transport: transport, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
			t.Cleanup(func() { _ = pm.Close() })
			_, reporter, _ := newPluginWorkerBackend(plugin.NewComponentRouter(pm))
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			binding := executor.LeaseBinding{Run: executor.RunBinding{RunID: "run"}, ExecutionID: "execution", Lease: executor.LeaseRef{Token: "lease", Generation: "opaque"}}
			evidence, err := executor.BuildExecutionEvidence(binding, "engine", []executor.ExecutionEvidenceInvocation{{StageID: "work", InvocationID: "launch", SuccessfulCompletions: new(uint32)}})
			if err != nil {
				t.Fatal(err)
			}
			err = reporter.Complete(ctx, "lease", executor.RunResult{ExecutionEvidence: evidence})
			var unsubmitted interface{ TerminalReportUnsubmitted() bool }
			wantSuccess := tc.replies[len(tc.replies)-1] == nil
			if (err == nil) != wantSuccess || errors.As(err, &unsubmitted) != tc.unsubmitted {
				t.Errorf("unexpected error classification: %v, want success=%t unsubmitted=%t", err, wantSuccess, tc.unsubmitted)
			}
			if len(transport.params) != len(tc.replies) {
				t.Fatalf("Complete calls=%d, want %d", len(transport.params), len(tc.replies))
			}
			for i, raw := range transport.params {
				wantDeadline, _ := ctx.Deadline()
				if !bytes.Equal(raw, transport.params[0]) || !transport.deadlines[i].Equal(wantDeadline) {
					t.Fatal("replay changed the payload or deadline")
				}
			}
		})
	}
}

func TestCompletionRejectionUsesEscalationComponent(t *testing.T) {
	pm := plugin.NewPluginManager()
	transport := &completeTestTransport{replies: []*plugin.ProtocolError{nil}}
	pm.InsertTestPlugin("operator-inbox", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "operator-inbox"}, Source: plugin.SourceProject},
		Transport:  transport, State: plugin.StateActive, ActiveComps: map[string]bool{"escalations": true},
	})
	t.Cleanup(func() { _ = pm.Close() })
	if err := completionEscalationObserver(pm, plugin.NewComponentRouter(pm))("task", "invalid_evidence"); err != nil {
		t.Fatal(err)
	}
	if len(transport.methods) != 1 || transport.methods[0] != "notify" || !bytes.Contains(transport.params[0], []byte(`"task_id":"task"`)) {
		t.Fatalf("unexpected operator notification: methods=%v, params=%q", transport.methods, transport.params)
	}

	missing := plugin.NewPluginManager()
	t.Cleanup(func() { _ = missing.Close() })
	if err := completionEscalationObserver(missing, plugin.NewComponentRouter(missing))("task", "invalid_evidence"); err == nil {
		t.Fatal("a missing operator inbox was reported as notified")
	}
}
