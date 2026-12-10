package dispatch

import (
	"context"
	"sync"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type schedulerMaintenanceKey struct{}
type schedulerMaintenance struct {
	mu      sync.Mutex
	stopped bool
	stop    context.CancelFunc
	cancel  context.CancelCauseFunc
	done    chan struct{}
}

func (m *schedulerMaintenance) retire() {
	m.mu.Lock()
	m.stopped = true
	m.stop()
	m.mu.Unlock()
	<-m.done
}
func stopSchedulerRenewal(ctx context.Context) {
	if m, ok := ctx.Value(schedulerMaintenanceKey{}).(*schedulerMaintenance); ok {
		m.retire()
	}
}

func (s *Service) maintainSchedulerSelection(ctx context.Context, b SchedulerBackend, lease daemonproto.SchedulerLeaseResult) (context.Context, func()) {
	preparation, cancel := context.WithCancelCause(ctx)
	renew, stop := context.WithCancel(ctx)
	m := &schedulerMaintenance{stop: stop, cancel: cancel, done: make(chan struct{})}
	preparation = context.WithValue(preparation, schedulerMaintenanceKey{}, m)
	cadence := min(lease.Grant.ExpiresAt.Sub(s.admissionNow())/3, time.Minute)
	if cadence <= 0 {
		close(m.done)
		cancel(ErrSchedulerRecoveryPending)
		stop()
		return preparation, func() { m.retire(); cancel(nil) }
	}
	go func() {
		defer close(m.done)
		timer := time.NewTicker(cadence)
		defer timer.Stop()
		for {
			select {
			case <-renew.Done():
				return
			case <-timer.C:
				p := daemonproto.SchedulerExtendParams{Version: 1, Acquisition: lease.Grant.Acquisition, By: cadence}
				_, err := schedulerCall(renew, daemonproto.MethodSchedulerExtend, p, b.ExtendSchedulerAcquisition)
				m.mu.Lock()
				if !m.stopped && err != nil {
					m.stopped = true
					cancel(err)
					stop()
				}
				done := m.stopped
				m.mu.Unlock()
				if done {
					return
				}
			}
		}
	}()
	return preparation, func() { m.retire(); cancel(nil) }
}
