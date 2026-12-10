package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type blockedNotificationAdmission struct {
	terminalAdmissionFunc
	selectFailure func(context.Context, TerminalPayload) error
}

func (a blockedNotificationAdmission) SelectTerminalNotificationFailure(ctx context.Context, payload TerminalPayload) error {
	return a.selectFailure(ctx, payload)
}

type signaledNotificationError struct{ reached chan struct{} }

func (e signaledNotificationError) Error() string {
	select {
	case <-e.reached:
	default:
		close(e.reached)
	}
	return "notification refused"
}

func TestRunFinalizerFinishRunWaitsForPreparation(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprint(refused), func(t *testing.T) {
			entered, release, reached := make(chan struct{}), make(chan struct{}), make(chan struct{})
			prepareDone, finishDone := make(chan error, 1), make(chan error, 1)
			preparationFailure := errors.New("readiness refused")
			calls, selections := 0, 0
			source := &MockTaskSource{FailFn: func(ctx context.Context, token, reason string) error {
				calls++
				if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil || token != "token" || !strings.HasPrefix(reason, "PROGRESS_REPORT_REFUSED:") {
					t.Errorf("prepared fallback lost context or payload: token=%s reason=%s error=%v", token, reason, ctx.Err())
				}
				return nil
			}}
			admission := blockedNotificationAdmission{
				terminalAdmissionFunc: func(ctx context.Context, _ PreparedOutcome, deadline time.Time) (TerminalDelivery, error) {
					close(entered)
					<-release
					if refused {
						return nil, preparationFailure
					}
					deliveryCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
					t.Cleanup(cancel)
					return &finalizerTestDelivery{ctx: deliveryCtx, publish: func(error) {}}, nil
				},
				selectFailure: func(ctx context.Context, payload TerminalPayload) error {
					selections++
					if ctx == nil {
						return errors.New("notification selection has no prepared context")
					}
					if _, ok := ctx.Deadline(); !ok || payload.Kind != TerminalReportFail {
						return errors.New("notification selection lost prepared readiness")
					}
					return nil
				},
			}
			f := NewRunFinalizer(context.Background(), RunFinalizerConfig{Lease: TaskLease{TaskID: "task", LeaseToken: "token"}, Source: source, Admission: admission})
			go func() {
				_, err := f.Prepare(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}, NotificationFailure: &TerminalNotificationFailure{ReasonPrefix: "PROGRESS_REPORT_"}})
				prepareDone <- err
			}()
			<-entered
			cause := &ProgressReportError{Outcome: ProgressReportRefused, Err: signaledNotificationError{reached: reached}}
			go func() { finishDone <- f.FinishRun(context.Background(), cause) }()
			<-reached
			var finishErr error
			early := false
			select {
			case finishErr = <-finishDone:
				early = true
				t.Error("FinishRun returned before terminal preparation completed")
			case <-time.After(50 * time.Millisecond):
			}
			close(release)
			prepareErr := <-prepareDone
			if !early {
				finishErr = <-finishDone
			}
			if refused {
				if !errors.Is(prepareErr, preparationFailure) || !errors.Is(finishErr, preparationFailure) || !errors.Is(finishErr, cause) || calls != 0 || selections != 0 {
					t.Errorf("failed preparation lost receipt: prepare=%v finish=%v reports=%d selections=%d", prepareErr, finishErr, calls, selections)
				}
			} else {
				var handled *HandledRunError
				if prepareErr != nil || !errors.As(finishErr, &handled) || !errors.Is(finishErr, cause) || calls != 1 || selections != 1 || !f.Receipt().Confirmed {
					t.Errorf("prepared notification fallback not delivered once: prepare=%v finish=%v reports=%d selections=%d", prepareErr, finishErr, calls, selections)
				}
			}
		})
	}
}
