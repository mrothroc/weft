package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

func TestRemoteRedispatchSettlementLostAcknowledgement(t *testing.T) {
	for _, cut := range []string{"before_apply", "after_apply", "after_read"} {
		t.Run(cut, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(t.TempDir(), "provider.json")
			p, err := receiptprovider.OpenSettlement(path, daemonproto.DispatchPendingEscalation{ID: "pause", TaskID: "task", Revision: "r1", Question: "question", ExecutorName: "engine", CreatedAt: time.Now().UTC(), Options: []string{}, Metadata: map[string]string{"run_id": "prior-run"}})
			if err != nil {
				t.Fatal(err)
			}
			fail := true
			lost := errors.New("lost response")
			invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if fail && cut == "before_apply" && method == daemonproto.MethodDispatchSettlementApply {
					fail = false
					return nil, lost
				}
				result, e := p.Invoke(ctx, method, raw)
				if e == nil && fail && method == daemonproto.MethodDispatchSettlementApply && cut == "after_apply" {
					fail = false
					return nil, lost
				}
				if e == nil && fail && method == daemonproto.MethodDispatchSettlementRead && cut == "after_read" {
					var r daemonproto.DispatchSettlementReadResult
					if json.Unmarshal(result, &r) == nil && len(r.Receipts) > 0 {
						fail = false
						return nil, lost
					}
				}
				return result, e
			}
			q := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
			c := &collaborators{now: time.Now().UTC()}
			resolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
			if err != nil {
				t.Fatal(err)
			}
			deps := dispatch.Deps{ProjectRoot: root, AdmissionScope: "remote-owner", Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c}, Enqueuer: q, ProcessResolver: resolver, EscalationProvider: mcp.NewProtocolEscalationProvider(invoke, root), EventSubscriber: c, ConsumerLiveness: c, Liveness: consumerliveness.Policy{Now: func() time.Time { return c.now }}}
			input := dispatch.RedispatchInput{TaskID: "task", Executor: "engine", Model: "model", AdmissionKey: "occurrence"}
			prepared, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			out, err := prepared.Submit(t.Context())
			prepared.FinalizeSession(t.Context())
			if err == nil || out.SubmissionOutcome != dispatch.SubmissionAccepted {
				t.Fatalf("lost acknowledgement outcome=%+v err=%v", out, err)
			}
			for _, effect := range c.effects {
				if effect == "subscribe" {
					t.Fatal("subscription preceded settlement acknowledgement")
				}
			}
			p, err = receiptprovider.OpenSettlement(path)
			if err != nil {
				t.Fatal(err)
			}
			if err = p.RotateSnapshot(); err != nil {
				t.Fatal(err)
			}
			p.TerminalizeTransferred("task")
			prepared, err = dispatch.NewService(deps).PrepareRedispatch(t.Context(), input, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			again, err := prepared.Submit(t.Context())
			prepared.FinalizeSession(t.Context())
			if err != nil || again.RunID != out.RunID || again.SessionID != out.SessionID || again.AdmissionKey != out.AdmissionKey {
				t.Fatalf("replay=%+v err=%v", again, err)
			}
			if len(c.effects) == 0 || c.effects[len(c.effects)-1] != "subscribe" {
				t.Fatal("settled remote redispatch did not subscribe")
			}
			rows, err := deps.EscalationProvider.ListPendingEscalations(t.Context())
			if err != nil || len(rows) != 0 {
				t.Fatal("resolution absent", err)
			}
		})
	}
}

func TestRemoteRedispatchUnsupportedRefusesBeforeEffects(t *testing.T) {
	c := &collaborators{now: time.Now().UTC()}
	deps := dispatch.Deps{ProjectRoot: t.TempDir(), Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c}, EscalationProvider: mcp.NewProtocolEscalationProvider(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("unsupported")
	}, "/project")}
	_, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{})
	if !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) {
		t.Fatal("typed atomic refusal lost", err)
	}
	if len(c.requests) != 0 {
		t.Fatal("unsupported remote provider accepted work")
	}
}
