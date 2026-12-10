package dispatch_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/testutil/receiptprovider"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type acceptanceBeforeError struct {
	*collaborators
	accepted []dispatch.EnqueueRequest
}

func (q *acceptanceBeforeError) SubmitTask(ctx context.Context, req dispatch.EnqueueRequest) error {
	if err := q.collaborators.SubmitTask(ctx, req); err != nil {
		return err
	}
	q.accepted = append(q.accepted, req)
	return nil
}

func TestPoolRunIdentityCharacterization_HoldsAcceptanceThenError(t *testing.T) {
	c := &collaborators{now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	provider := process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML})
	resolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), provider)
	if err != nil {
		t.Fatal(err)
	}
	// The public enqueuer collaborator accepts, then reports a transport error.
	cause := errors.New("acknowledgment lost after queue acceptance")
	q := &acceptanceBeforeError{collaborators: c}
	q.receiptProviderFor(q).Hooks.After = func(_ context.Context, method string) error {
		if method == daemonproto.MethodEnqueue {
			return cause
		}
		return nil
	}
	root := t.TempDir()
	service := dispatch.NewService(dispatch.Deps{
		Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c},
		Enqueuer:  q, WorkSessionBeginner: c,
		ProcessResolver: resolver, EscalationProvider: &receiptprovider.Escalations{Source: c, Path: filepath.Join(root, ".weft", "daemon.db")}, ConsumerLiveness: c,
		Liveness: consumerliveness.Policy{Now: func() time.Time { return c.now }}, ProjectRoot: root,
	})
	p, err := service.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	c.effects = nil
	// Token-safe errors and diagnostics: preserve the lost-reply cause privately without rendering provider text.
	first, err := p.Submit(t.Context())
	if err == nil || !errors.Is(err, cause) || strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("submit error=%v, want lost acceptance acknowledgment", err)
	}
	p.FinalizeSession(t.Context())
	if len(q.accepted) != 1 || len(c.ends) != 0 {
		t.Fatalf("accepted=%d abandoned=%v", len(q.accepted), c.ends)
	}
	// Exclusive preliminary ownership (AC8): provider reopen proves task ownership, without a host Get.
	requireEffects(t, c, "reopen", "submit")
	replay, e := service.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model", AdmissionKey: first.AdmissionKey}, dispatch.ConfigSnapshot{})
	if e != nil {
		t.Fatal(e)
	}
	accepted, e := replay.Submit(t.Context())
	replay.FinalizeSession(t.Context())
	// Exact reconciliation state machine: retained acceptance reconciles read-only and transfers the original session.
	if e != nil || accepted.SubmissionOutcome != dispatch.SubmissionAccepted || accepted.RunID != first.RunID || len(q.accepted) != 1 || len(c.ends) != 0 {
		t.Fatalf("receipt replay=%+v err=%v", accepted, e)
	}
}

func TestPoolRunIdentityCharacterization_PreparedSubmissionOwnership(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		t.Run(map[bool]string{false: "enqueue", true: "redispatch"}[redispatch], func(t *testing.T) {
			s, c := newService(t)
			submit, finalize, err := prepare(t, s, redispatch)
			if err != nil {
				t.Fatal(err)
			}
			c.effects = nil
			if err := submit(t.Context()); err != nil {
				t.Fatal(err)
			}
			before := len(c.effects)
			if err := submit(t.Context()); err == nil || len(c.effects) != before {
				t.Fatalf("second Submit error=%v effects=%v", err, c.effects)
			}
			finalize(t.Context())
			if len(c.ends) != 0 {
				t.Fatalf("transferred session was abandoned: %v", c.ends)
			}
		})
	}
}

func TestPoolRunIdentityCharacterization_PreparationRefusalHasNoWrites(t *testing.T) {
	s, c := newService(t)
	c.fail = "pulse"
	if _, err := s.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{}); err == nil {
		t.Fatal("unavailable consumer admitted redispatch")
	}
	requireEffects(t, c, "get", "pending", "workflow", "pulse")
	if len(c.requests) != 0 || len(c.ends) != 0 {
		t.Fatalf("preparation refusal wrote queue/session effects: requests=%v ends=%v", c.requests, c.ends)
	}
}
