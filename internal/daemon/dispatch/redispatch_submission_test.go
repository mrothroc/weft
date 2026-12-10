package dispatch_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type testSubmissionRefusal struct{ error }

func (testSubmissionRefusal) SubmissionDisposition() string { return "rejected" }
func (e testSubmissionRefusal) Unwrap() error               { return e.error }

func TestRedispatchUnknownRetrySameFrozenRequest(t *testing.T) {
	for _, cause := range []error{errors.New("lost acknowledgment"), context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			deps, probe := newRedispatchFixture(t)
			probe.submitErr = cause
			lost := strings.Contains(cause.Error(), "lost")
			if lost {
				probe.submitErr = nil
				probe.receiptProviderFor(probe).Hooks.After = func(_ context.Context, method string) error {
					if method == daemonproto.MethodEnqueue {
						return cause
					}
					return nil
				}
			}
			first := prepareRedispatch(t, deps, "")
			out, err := first.Submit(t.Context())
			first.FinalizeSession(t.Context())
			if !errors.Is(err, cause) || out.Status != "submission_unknown" || out.RunID == "" {
				t.Fatalf("unknown outcome=%+v error=%v", out, err)
			}
			if probe.status != "working" || len(probe.ends) != 0 {
				t.Fatalf("unknown compensated/abandoned: %s %v", probe.status, probe.effects)
			}
			before := len(probe.effects)
			probe.submitErr = nil
			retry := prepareRedispatch(t, deps, "")
			again, err := retry.Submit(t.Context())
			retry.FinalizeSession(t.Context())
			// Exact reconciliation state machine: read retained acceptance, or resend the frozen candidate only when absent.
			if err != nil || again.SubmissionOutcome != dispatch.SubmissionAccepted {
				t.Fatal(err)
			}
			for _, effect := range probe.effects[before:] {
				if effect == "reopen" || effect == "restore" || effect == "begin" || effect == "end" {
					t.Fatalf("unsafe retry effect: %v", probe.effects[before:])
				}
			}
			wantCalls := 2
			if lost {
				wantCalls = 1
			}
			// Exact reconciliation state machine: fault location determines calls while every frozen field remains identical.
			if out.RunID != again.RunID || out.AdmissionKey != again.AdmissionKey || out.SessionID != again.SessionID || out.DispatchedAt != again.DispatchedAt || len(probe.requests) != wantCalls || !reflect.DeepEqual(probe.requests[0], probe.requests[len(probe.requests)-1]) {
				t.Fatalf("retry changed identity/payload: %+v -> %+v", out, again)
			}
		})
	}
}
func TestRedispatchDefiniteRejectionCompensatesAndRetriesSameKey(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	cause := errors.New("invalid admission")
	probe.submitErr = testSubmissionRefusal{cause}
	first := prepareRedispatch(t, deps, "")
	out, err := first.Submit(t.Context())
	first.FinalizeSession(t.Context())
	if !errors.Is(err, cause) || probe.status != "paused" || len(probe.ends) != 1 {
		t.Fatalf("rejection outcome=%+v error=%v status=%s ends=%v", out, err, probe.status, probe.ends)
	}
	probe.submitErr = nil
	deps.WorkSessionBeginner = &safetySessions{}
	retry := prepareRedispatch(t, deps, "")
	again, err := retry.Submit(t.Context())
	retry.FinalizeSession(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out.AdmissionKey != again.AdmissionKey || out.RunID == again.RunID {
		t.Fatalf("rejection retry changed occurrence: %+v -> %+v", out, again)
	}
}
func TestRedispatchReopenedRetryRejectionDoesNotCompensateOrAbandon(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	probe.submitErr = context.DeadlineExceeded
	first := prepareRedispatch(t, deps, "")
	_, _ = first.Submit(t.Context())
	first.FinalizeSession(t.Context())
	probe.submitErr = testSubmissionRefusal{errors.New("forbidden now")}
	retry := prepareRedispatch(t, deps, "")
	out, err := retry.Submit(t.Context())
	retry.FinalizeSession(t.Context())
	if err == nil || out.Status != "submission_unknown" || probe.status != "working" || len(probe.ends) != 0 {
		t.Fatalf("retry rejection undid possible acceptance: out=%+v err=%v effects=%v", out, err, probe.effects)
	}
}

func TestRedispatchDefiniteRejectionCleanupSurvivesCancellation(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe.submit = func(_ dispatch.EnqueueRequest) error { cancel(); return testSubmissionRefusal{context.Canceled} }
	p := prepareRedispatch(t, deps, "")
	_, err := p.Submit(ctx)
	p.FinalizeSession(ctx)
	if !errors.Is(err, context.Canceled) || probe.status != "paused" || len(probe.ends) != 1 {
		t.Fatalf("detached compensation failed: error=%v status=%s ends=%v", err, probe.status, probe.ends)
	}
}
