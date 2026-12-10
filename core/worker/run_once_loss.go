package worker

import (
	"context"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
)

// RunLossReportState describes the disposition of a named placement's loss.
type RunLossReportState string

const (
	// RunLossConfirmed means the provider acknowledged the loss-only report.
	RunLossConfirmed RunLossReportState = "confirmed"
	// RunLossUnconfirmed means acknowledgment was unavailable and evidence is pending.
	RunLossUnconfirmed RunLossReportState = "unconfirmed"
	// RunLossSuperseded means a confirmed terminal receipt won over the loss.
	RunLossSuperseded RunLossReportState = "superseded"
)

// RunLossDisposition records the selected lease loss after finalization.
// Identity contains a bearer reference and is restricted to trusted callers.
// Err is populated only when Reported is RunLossUnconfirmed.
type RunLossDisposition struct {
	Identity executor.LeaseLoss `json:"-"`
	Reported RunLossReportState
	Err      *RunLossReportError `json:"-"`
}

func (d RunLossDisposition) String() string {
	return "run lease loss disposition: " + string(d.Reported)
}
func (d RunLossDisposition) GoString() string { return d.String() }

// RunLossReportError records an unconfirmed loss delivery. The printable
// diagnostic excludes the provider error, which may contain credentials.
type RunLossReportError struct {
	cause error
}

func (*RunLossReportError) Error() string      { return "run lease loss report unconfirmed" }
func (e *RunLossReportError) GoString() string { return e.Error() }
func (e *RunLossReportError) Unwrap() error    { return e.cause }

const (
	namedLossReportBudget   = 5 * time.Second
	namedLossReportAttempts = 3
	namedLossReportDelay    = 100 * time.Millisecond
)

func (o *RunObservation) recordNamedLoss(ctx context.Context, h *LeaseHandle, finalizer *executor.RunFinalizer, source executor.TaskSource, runErr error) {
	settled := finalizer.SettleLoss(ctx, runErr)
	if settled.Loss == nil {
		return
	}
	o.Terminal = settled.Receipt
	o.Loss = &RunLossDisposition{Identity: *settled.Loss}
	if settled.Superseded {
		o.Loss.Reported = RunLossSuperseded
		return
	}
	if err := deliverNamedRunLoss(h, source, *settled.Loss); err != nil {
		o.Loss.Reported = RunLossUnconfirmed
		o.Loss.Err = err
		return
	}
	o.Loss.Reported = RunLossConfirmed
}

// deliverNamedRunLoss sends the named run's loss-only report through the one
// loss publisher, synchronously and within its bounded budget.
func deliverNamedRunLoss(h *LeaseHandle, source executor.TaskSource, loss executor.LeaseLoss) *RunLossReportError {
	parent := context.WithValue(h.parent, leaseHandleKey{}, h)
	drain := executor.ProcessDrainEvidenceFromContext(parent)
	if frozen := h.outcome.LossProcessDrain(); frozen != nil {
		drain = *frozen
	}
	parent = executor.WithProcessDrainEvidence(parent, drain)
	if err := publishRunLoss(parent, source, nil, loss, runLossPublication{bounded: true}); err != nil {
		return &RunLossReportError{cause: err}
	}
	return nil
}

// runLossPublication selects how publishRunLoss delivers. The default retries
// in the background until confirmed, joined by launch when set. bounded
// delivers synchronously within namedLossReportBudget and
// namedLossReportAttempts, and returns the final failure.
type runLossPublication struct {
	launch  func() func()
	bounded bool
}

func publishRunLoss(parent context.Context, source executor.TaskSource, observe LeaseLossObserver, loss executor.LeaseLoss, publication runLossPublication) error {
	drain := executor.ProcessDrainEvidenceFromContext(parent)
	parent = executor.WithProcessDrainEvidence(parent, drain)
	publish := func(state string) {
		if observe != nil {
			observe(loss, state)
		}
	}
	report := func(budget time.Duration) (context.Context, context.CancelFunc) {
		binding, _ := executor.LeaseBindingFromContext(parent)
		if binding.ExecutionID != loss.ExecutionID || binding.TaskID != loss.TaskID || binding.Lease != loss.Lease {
			binding = executor.LeaseBinding{ExecutionID: loss.ExecutionID, TaskID: loss.TaskID, Lease: loss.Lease}
		}
		return context.WithTimeout(executor.WithLeaseBinding(context.WithoutCancel(parent), binding), budget)
	}
	confirm := func() {
		if handle, _ := parent.Value(leaseHandleKey{}).(*LeaseHandle); handle != nil {
			handle.confirmProcessLoss(drain)
		}
	}
	reporter, ok := source.(LeaseLossReporter)
	if publication.bounded {
		if !ok {
			return errors.New("lease loss reporter unavailable")
		}
		ctx, cancel := report(namedLossReportBudget)
		defer cancel()
		var err error
		for attempt := 1; attempt <= namedLossReportAttempts && ctx.Err() == nil; attempt++ {
			if err = reporter.ReportLeaseLoss(ctx, loss); err == nil {
				confirm()
				return nil
			}
			if attempt == namedLossReportAttempts || !sleepOrDone(ctx, namedLossReportDelay) {
				break
			}
		}
		return errors.Join(err, ctx.Err())
	}
	publish("cleanup_pending")
	if !ok {
		publish("cleanup_unavailable")
		return nil
	}
	var joined func()
	if publication.launch != nil {
		joined = publication.launch()
	}
	go func() {
		if joined != nil {
			defer joined()
		}
		for {
			ctx, cancel := report(5 * time.Second)
			err := reporter.ReportLeaseLoss(ctx, loss)
			cancel()
			if err == nil {
				confirm()
				publish("confirmed")
				return
			}
			publish("cleanup_pending")
			if !sleepOrDone(parent, time.Second) {
				return
			}
		}
	}()
	return nil
}
