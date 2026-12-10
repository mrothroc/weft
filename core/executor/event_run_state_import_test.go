package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
)

type importSinkProbe struct {
	RunStateStore
	calls   int
	err     error
	receipt *RunStateReceipt
}

func (p *importSinkProbe) Import(_ context.Context, r ImportRequest) (RunStateReceipt, error) {
	p.calls++
	if p.receipt != nil {
		return *p.receipt, nil
	}
	if p.err != nil {
		return RunStateReceipt{}, p.err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return RunStateReceipt{}, err
	}
	sum := sha256.Sum256(raw)
	return RunStateReceipt{RunID: r.TargetRunID, Revision: 1, Digest: hex.EncodeToString(sum[:])}, nil
}

type importRecordingSink struct {
	EventSink
	events []RunEvent
	refuse bool
}

func (s *importRecordingSink) Deliver(ctx context.Context, e RunEvent) (EventReceipt, error) {
	s.events = append(s.events, e)
	if s.refuse {
		return EventReceipt{}, errors.New("required import refused")
	}
	return s.EventSink.Deliver(ctx, e)
}
func TestSinkRunStateImportRequiresAcknowledgment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, refuse := range []bool{false, true} {
		t.Run(map[bool]string{false: "acknowledged", true: "refused"}[refuse], func(t *testing.T) {
			b := eventTestBinding()
			p := &importSinkProbe{}
			sink := &importRecordingSink{EventSink: NewLegacyEventSink(b, LegacyEventPorts{RunStates: p}), refuse: refuse}
			session, err := NewRunEventSession(b, sink, 1)
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithRunEventSession(WithLeaseBinding(t.Context(), b), session)
			r, err := NewSinkRunStateStore(session, p).Import(ctx, ImportRequest{SourceRunID: "source", SourceRevision: 4, TargetRunID: b.Run.RunID, HandoffReceipt: "certificate"})
			if len(sink.events) != 1 || sink.events[0].Kind != "run_state_mutation" || sink.events[0].Durability != "required" {
				t.Fatalf("import bypassed required sink: events=%v physical_calls=%d", sink.events, p.calls)
			}
			if refuse {
				var recovery *RunStateRecoveryError
				if !errors.As(err, &recovery) || p.calls != 0 || session.CheckWorkflowEffects() == nil {
					t.Fatalf("import refusal admitted effects: calls=%d err=%v", p.calls, err)
				}
			} else if err != nil || p.calls != 1 || r.RunID != b.Run.RunID || r.Revision != 1 {
				t.Fatal(r, p.calls, err)
			}
		})
	}
}

func TestSinkRunStateImportRefusesForeignTargetAndInvalidReceipts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, fault := range []string{"foreign-target", "wrong-run", "wrong-revision", "wrong-digest", "missing-receipt"} {
		t.Run(fault, func(t *testing.T) {
			b := eventTestBinding()
			request := ImportRequest{SourceRunID: "source", SourceRevision: 4, TargetRunID: b.Run.RunID, HandoffReceipt: "certificate"}
			receipt := RunStateReceipt{RunID: b.Run.RunID, Revision: 1, Digest: RunStateImportDigest(request)}
			probe := &importSinkProbe{receipt: &receipt}
			switch fault {
			case "foreign-target":
				request.TargetRunID = "foreign"
			case "wrong-run":
				receipt.RunID = "foreign"
			case "wrong-revision":
				receipt.Revision++
			case "wrong-digest":
				receipt.Digest = "foreign"
			case "missing-receipt":
				receipt = RunStateReceipt{}
			}
			session, err := NewRunEventSession(b, NewLegacyEventSink(b, LegacyEventPorts{RunStates: probe}), 1)
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithRunEventSession(WithLeaseBinding(t.Context(), b), session)
			_, err = NewSinkRunStateStore(session, probe).Import(ctx, request)
			var recovery *RunStateRecoveryError
			if !errors.As(err, &recovery) || session.CheckWorkflowEffects() == nil {
				t.Fatal("unconfirmed import admitted effects", err)
			}
			if fault == "foreign-target" && probe.calls != 0 {
				t.Fatal("foreign import reached physical writer")
			}
		})
	}
}
