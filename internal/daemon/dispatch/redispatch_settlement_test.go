package dispatch_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type redispatchProbe struct {
	*collaborators
	status, escalationID, taskID string
	submitErr, resolveErr        error
	submit                       func(dispatch.EnqueueRequest) error
	missing                      bool
	onGet                        func()
	onReopen                     func()
}

func (p *redispatchProbe) Get(_ context.Context, id string) (*dispatch.DispatchTask, error) {
	if p.onGet != nil {
		p.onGet()
	}
	if p.missing {
		return nil, p.effect("get")
	}
	return &dispatch.DispatchTask{ID: id, Status: p.status}, p.effect("get")
}
func (p *redispatchProbe) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return []*escalation.Escalation{{ID: p.escalationID, TaskID: p.taskID, ExecutorName: "engine", Metadata: map[string]string{"run_id": "previous-run"}}}, p.effect("pending")
}
func (p *redispatchProbe) ReopenForRedispatch(context.Context, string, string, string) error {
	if err := p.effect("reopen"); err != nil {
		return err
	}
	if p.missing {
		return dispatch.ErrOccurrenceNeedsRecovery
	}
	if p.status != p.EscalatedState() {
		return fmt.Errorf("task %s is not escalated (status: %s)", p.taskID, p.status)
	}
	p.status = "working"
	if p.onReopen != nil {
		p.onReopen()
	}
	return nil
}
func (p *redispatchProbe) RestoreEscalated(ctx context.Context, _, _ string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("restore context unbounded")
	}
	p.status = p.EscalatedState()
	return p.effect("restore")
}
func (p *redispatchProbe) SubmitTask(ctx context.Context, r dispatch.EnqueueRequest) error {
	if err := p.collaborators.SubmitTask(ctx, r); err != nil {
		return err
	}
	if p.submit != nil {
		return p.submit(r)
	}
	return p.submitErr
}
func (p *redispatchProbe) ResolveEscalation(context.Context, string, string, string) (*escalation.Escalation, error) {
	if err := p.effect("resolve"); err != nil {
		return nil, err
	}
	return nil, p.resolveErr
}
func newRedispatchFixture(t *testing.T) (dispatch.Deps, *redispatchProbe) {
	t.Helper()
	c := &collaborators{now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	p := &redispatchProbe{collaborators: c, status: "paused", escalationID: "pause", taskID: "task"}
	root := t.TempDir()
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
	if err != nil {
		t.Fatal(err)
	}
	return dispatch.Deps{ProjectRoot: root, AdmissionJournal: admissionstore.New(filepath.Join(root, "daemon.db")), Hydration: &dispatch.DispatchDeps{Lifecycle: p, Hydrator: p}, Enqueuer: p, WorkSessionBeginner: p, ProcessResolver: resolver, EscalationProvider: &receiptprovider.Escalations{Source: p, Path: filepath.Join(root, "daemon.db")}, EventSubscriber: p, ConsumerLiveness: p, Liveness: consumerliveness.Policy{Now: func() time.Time { return c.now }}}, p
}
func prepareRedispatch(t *testing.T, deps dispatch.Deps, key string) *dispatch.PreparedRedispatch {
	t.Helper()
	p, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: deps.Hydration.Lifecycle.(*redispatchProbe).taskID, Model: "model", AdmissionKey: key}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func TestRedispatchCharacterization_UnclassifiedErrorsHoldSession(t *testing.T) {
	for name, cause := range map[string]error{"generic": errors.New("ack lost"), "cancelled": context.Canceled, "deadline": context.DeadlineExceeded, "refused": &transport.ProtocolError{Code: transport.ProtocolCodeInvalid, Message: "invalid"}} {
		t.Run(name, func(t *testing.T) {
			deps, probe := newRedispatchFixture(t)
			probe.submitErr = cause
			p := prepareRedispatch(t, deps, "")
			probe.effects = nil
			_, err := p.Submit(t.Context())
			p.FinalizeSession(t.Context())
			// Token-safe errors and diagnostics: preserve private classification while excluding raw provider diagnostics.
			if err == nil || !errors.Is(err, cause) || strings.Contains(err.Error(), cause.Error()) {
				t.Fatalf("submit error=%v", err)
			}
			// Exclusive preliminary ownership (AC8): guarded reopen proves provider ownership without a host Get.
			requireEffects(t, probe.collaborators, "reopen", "submit")
			if probe.status != "working" || len(probe.ends) != 0 {
				t.Fatalf("status=%s ends=%v", probe.status, probe.ends)
			}
		})
	}
}
func TestRedispatchCharacterization_ResolutionFailureReturned(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	probe.resolveErr = errors.New("resolution unavailable")
	p := prepareRedispatch(t, deps, "")
	probe.effects = nil
	out, err := p.Submit(t.Context())
	p.FinalizeSession(t.Context())
	if !errors.Is(err, probe.resolveErr) || out.Status != "occurrence_needs_operator_recovery" {
		t.Fatalf("outcome=%+v error=%v", out, err)
	}
	// Host-owned post-acceptance resolution: subscribe follows committed atomic settlement, never a failed transaction.
	requireEffects(t, probe.collaborators, "reopen", "submit", "resolve")
	if len(probe.ends) != 0 {
		t.Fatalf("accepted session abandoned: %v", probe.ends)
	}
	probe.resolveErr = nil
	replay := prepareRedispatch(t, deps, "")
	before := len(probe.requests)
	_, err = replay.Submit(t.Context())
	replay.FinalizeSession(t.Context())
	// Host-owned post-acceptance resolution: retry settles the accepted run read-only before subscription.
	if err != nil || len(probe.requests) != before || probe.effects[len(probe.effects)-1] != "subscribe" {
		t.Fatalf("settlement retry err=%v effects=%v", err, probe.effects)
	}
}

// Once the provider has applied reopen the task is legitimately past
// escalation, so a replay that never reached queue submission must still
// submit, not seal.
func TestRedispatchReplayAfterAckedReopenStillSubmits(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	first := prepareRedispatch(t, deps, "acked-replay")
	ctx, cancel := context.WithCancel(t.Context())
	probe.onReopen = cancel
	interrupted, err := first.Submit(ctx)
	if err == nil {
		t.Fatal("interrupted submission unexpectedly succeeded")
	}
	first.FinalizeSession(t.Context())
	probe.onReopen = nil
	selector := admissionstore.RecoverySelector{Key: interrupted.AdmissionKey, RunID: interrupted.RunID}
	view, err := deps.AdmissionJournal.InspectRecovery(t.Context(), selector, "test")
	if err != nil {
		t.Fatal(err)
	}
	// The provider applied reopen; the interruption may have lost the host's
	// acknowledgement, which the replay reconciles from the provider receipt.
	if reopen := view.Submission.Effects["reopen"].State; (reopen != "ack" && reopen != "intent") || view.Submission.Mode != "" || view.Submission.Sealed {
		t.Fatalf("precondition: want applied reopen, no submission intent, unsealed; got reopen=%q mode=%q sealed=%t", reopen, view.Submission.Mode, view.Submission.Sealed)
	}
	if probe.status == probe.EscalatedState() {
		t.Fatalf("precondition: task still escalated after acked reopen")
	}

	replay := prepareRedispatch(t, deps, "acked-replay")
	probe.effects = nil
	out, err := replay.Submit(t.Context())
	replay.FinalizeSession(t.Context())
	if err != nil || out.SubmissionOutcome != dispatch.SubmissionAccepted {
		t.Fatalf("acked-reopen replay = %q err=%v, want accepted", out.SubmissionOutcome, err)
	}
	if !slices.Contains(probe.effects, "submit") || slices.Contains(probe.effects, "reopen") {
		t.Fatalf("acked-reopen replay effects = %v, want submit without a second reopen", probe.effects)
	}
	view, err = deps.AdmissionJournal.InspectRecovery(t.Context(), selector, "test")
	if err != nil {
		t.Fatal(err)
	}
	if view.Submission.Sealed {
		t.Fatal("acked-reopen replay was sealed")
	}
}

func TestRedispatchReplayRejectsTaskGoneAfterAdmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*redispatchProbe)
	}{
		{"deleted", func(p *redispatchProbe) { p.missing = true }},
		{"cancelled", func(p *redispatchProbe) { p.status = "cancelled" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, probe := newRedispatchFixture(t)
			prepareRedispatch(t, deps, "gone-replay")
			tc.mutate(probe)
			replay := prepareRedispatch(t, deps, "gone-replay")
			probe.effects = nil

			out, err := replay.Submit(t.Context())
			replay.FinalizeSession(t.Context())
			if out.SubmissionOutcome != dispatch.SubmissionRejected || err == nil {
				t.Errorf("replay outcome = %q, err = %v, want rejected with an error", out.SubmissionOutcome, err)
			}
			if slices.Contains(probe.effects, "reopen") || slices.Contains(probe.effects, "submit") {
				t.Errorf("replay reached reopen or submit: %v", probe.effects)
			}
			view, err := deps.AdmissionJournal.InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: out.AdmissionKey, RunID: out.RunID}, "test")
			if err != nil {
				t.Fatal(err)
			}
			if !view.Submission.Sealed || !view.Submission.Compensated() {
				t.Errorf("admission sealed = %t, compensated = %t", view.Submission.Sealed, view.Submission.Compensated())
			}
			wantEnd := out.SessionID + ":" + dispatch.WorkSessionStatusAbandoned
			if !slices.Equal(probe.ends, []string{wantEnd}) {
				t.Errorf("session ends = %v, want [%s]", probe.ends, wantEnd)
			}
		})
	}
}
