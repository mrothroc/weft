package worker

import (
	"context"
	"errors"
	"fmt"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

func startRunLeaseRenewal(h *LeaseHandle, authority any, ttl, cadence time.Duration, pump *renewalEventPump) error {
	return bootstrapRunLeaseRenewal(h, authority, ttl, cadence, false, pump)
}

func bootstrapRunLeaseRenewal(h *LeaseHandle, authority any, ttl, cadence time.Duration, resume bool, pump *renewalEventPump) error {
	observer := newLeaseRenewalObserver()
	original, ok := authority.(LeaseRenewer)
	if !ok {
		cause := fmt.Errorf("worker refuses execution: provider %T does not support worker_renew", authority)
		h.loseRenewal(executor.LeaseLossRenewalUnavailable, cause)
		return fmt.Errorf("%s: %w", cause, h.LossError())
	}
	controller := newRenewalController(h, original, cadence)
	controller.observer = observer
	if err := controller.admit(ttl, resume); err != nil {
		return err
	}
	h.mu.Lock()
	h.renewal = controller
	h.mu.Unlock()
	if pump != nil {
		pump.TryObserveAccepted(controller, 0)
	}
	return h.LossError()
}
func signalRunLeaseRenewal(h *LeaseHandle, pump *renewalEventPump) error {
	h.mu.Lock()
	c := h.renewal
	h.mu.Unlock()
	if c == nil {
		return errors.New("renewal not admitted")
	}
	c.mu.Lock()
	before := c.epoch
	c.mu.Unlock()
	if err := c.renew(false, false); err != nil {
		return err
	}
	if pump != nil {
		pump.TryObserveAccepted(c, before)
	}
	return nil
}

func (h *LeaseHandle) confirmManagedEntry(ctx context.Context) error {
	if err := h.Check(); err != nil {
		return err
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if binding, ok := executor.LeaseBindingFromContext(ctx); !ok || !binding.Equal(h.binding) {
		return h.refuseManagedEntry(ctx, errors.New("entry renewal binding does not match the captured grant"))
	}
	h.mu.Lock()
	controller := h.renewal
	h.mu.Unlock()
	if controller == nil {
		return h.refuseManagedEntry(ctx, errors.New("entry renewal not admitted"))
	}
	confirmed, err := controller.confirmEntry()
	return h.finishManagedEntry(ctx, confirmed, err)
}

func (h *LeaseHandle) finishManagedEntry(ctx context.Context, confirmed bool, err error) error {
	if loss := h.Check(); loss != nil {
		return loss
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err != nil {
		return h.refuseManagedEntry(ctx, err)
	}
	if !confirmed {
		return h.refuseManagedEntry(ctx, errors.New("entry renewal returned no fresh confirmation"))
	}
	return nil
}

func runRenewalCadence(ctx context.Context, h *LeaseHandle, cadence time.Duration, pump *renewalEventPump) func() {
	return runRenewalCadenceWithTicker(ctx, h, cadence, pump, newWorkerTicker)
}

type workerTickerFactory func(time.Duration, execproc.TimeoutSource) (<-chan time.Time, func())

func newWorkerTicker(cadence time.Duration, source execproc.TimeoutSource) (<-chan time.Time, func()) {
	if source != nil {
		if fired := source(cadence); fired != nil {
			ticks := make(chan time.Time)
			stop, joined := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(joined)
				for {
					select {
					case <-stop:
						return
					case _, more := <-fired:
						select {
						case <-stop:
							return
						case ticks <- time.Now():
						}
						if !more {
							return
						}
					}
				}
			}()
			return ticks, func() { close(stop); <-joined }
		}
	}
	ticker := time.NewTicker(cadence)
	return ticker.C, ticker.Stop
}

func runRenewalCadenceWithTicker(ctx context.Context, h *LeaseHandle, cadence time.Duration, pump *renewalEventPump, factory workerTickerFactory) func() {
	driver, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticks, stop := factory(cadence, execproc.TimeoutSourceFromContext(ctx, "worker-renewal-tick"))
		defer stop()
		for {
			select {
			case <-driver.Done():
				return
			case <-ticks:
				if !h.Active() {
					return
				}
				if signalRunLeaseRenewal(h, pump) != nil {
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(executor.TerminalDrainBudget):
		}
	}
}
func declineRunAdmission(parent context.Context, authority any, lease *executor.TaskLease) {
	decliner, ok := authority.(LeaseDecliner)
	if !ok || lease == nil || lease.LeaseToken == "" || lease.LeaseGeneration == "" {
		return
	}
	binding := executor.LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
	ctx, cancel := context.WithTimeout(executor.WithLeaseBinding(context.WithoutCancel(parent), binding), 2*time.Second)
	defer cancel()
	reply := make(chan error, 1)
	go func() { reply <- decliner.DeclineLease(ctx, binding.Lease) }()
	select {
	case <-reply:
	case <-ctx.Done():
	}
}
