package executor

import (
	"context"
	"errors"
	"testing"
)

type stateSinkProbe struct {
	RunStateStore
	calls int
	err   error
}

func (p *stateSinkProbe) Apply(_ context.Context, rev uint64, m RunStateMutation) (RunStateReceipt, error) {
	p.calls++
	if p.err != nil {
		return RunStateReceipt{}, p.err
	}
	return RunStateReceipt{RunID: "envelope-run", Revision: rev + 1, Digest: RunStateMutationDigest(rev, m)}, nil
}
func TestRunStateRequiredSinkFailure(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "unconfirmed"}[failure], func(t *testing.T) {
			binding := eventTestBinding()
			p := &stateSinkProbe{}
			if failure {
				p.err = errors.New("uncertain physical commit")
			}
			s, err := NewRunEventSession(binding, NewLegacyEventSink(binding, LegacyEventPorts{RunStates: p}), 1)
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithRunEventSession(WithLeaseBinding(t.Context(), binding), s)
			_, err = NewSinkRunStateStore(s, p).Apply(ctx, 0, RunStateMutation{Kind: "init"})
			if failure {
				var recovery *RunStateRecoveryError
				if !errors.As(err, &recovery) || s.CheckWorkflowEffects() == nil {
					t.Fatal("required failure did not block effects", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if p.calls != 1 {
				t.Fatal(p.calls)
			}
		})
	}
}
func TestRunStateMissingSinkCannotAcknowledge(t *testing.T) {
	binding := eventTestBinding()
	s, err := NewRunEventSession(binding, NewLegacyEventSink(binding, LegacyEventPorts{}), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = NewSinkRunStateStore(s, nil).Apply(t.Context(), 0, RunStateMutation{Kind: "init"}); err == nil || s.CheckWorkflowEffects() == nil {
		t.Fatal("missing physical persistence accepted", err)
	}
}

type wrongStateReceipt struct{ RunStateStore }

func (wrongStateReceipt) Apply(context.Context, uint64, RunStateMutation) (RunStateReceipt, error) {
	return RunStateReceipt{RunID: "other", Revision: 100, Digest: "wrong"}, nil
}
func TestRunStatePhysicalReceiptMismatch(t *testing.T) {
	b := eventTestBinding()
	s, err := NewRunEventSession(b, NewLegacyEventSink(b, LegacyEventPorts{RunStates: wrongStateReceipt{}}), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = NewSinkRunStateStore(s, wrongStateReceipt{}).Apply(t.Context(), 0, RunStateMutation{Kind: "init"}); err == nil || s.CheckWorkflowEffects() == nil {
		t.Fatal("wrong mutation acknowledged", err)
	}
}

type malformedStateEventSink struct{ kind string }

func (s malformedStateEventSink) Deliver(_ context.Context, event RunEvent) (EventReceipt, error) {
	receipt := EventReceipt{EventID: event.EventID, Sequence: event.Sequence, Accepted: true, Guarantee: "local-observation-only"}
	switch s.kind {
	case "mismatch":
		receipt.EventID = "foreign"
	case "changed-event":
		event.Kind = "progress"
		receipt.Event = &event
	case "unaccepted":
		receipt.Accepted = false
	}
	return receipt, nil
}
func TestRunStateEventReceiptBoundary(t *testing.T) {
	for _, kind := range []string{"omitted-event", "mismatch", "changed-event", "unaccepted"} {
		t.Run(kind, func(t *testing.T) {
			session, err := NewRunEventSession(eventTestBinding(), malformedStateEventSink{kind}, 1)
			if err != nil {
				t.Fatal(err)
			}
			_, err = NewSinkRunStateStore(session, nil).Apply(t.Context(), 0, RunStateMutation{Kind: "init"})
			if kind == "omitted-event" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var recovery *RunStateRecoveryError
			if !errors.As(err, &recovery) || session.CheckWorkflowEffects() == nil {
				t.Fatalf("unconfirmed state escaped recovery: %v", err)
			}
		})
	}
}
