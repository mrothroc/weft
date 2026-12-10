package worker

import (
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// LeaseRootValidity is a read-only view of the existing ordinary-effect fence.
// Neither the registry nor a verifier connection can renew this authority.
func (h *LeaseHandle) LeaseRootValidity() (time.Duration, <-chan struct{}, error) {
	h.mu.Lock()
	now := time.Now
	if h.authorityNow != nil {
		now = h.authorityNow
	}
	expired := !h.authorityDeadline.IsZero() && !now().Before(h.authorityDeadline)
	h.mu.Unlock()
	if expired {
		return 0, nil, coreplugin.ErrLeaseRootExpired
	}
	if err := h.Check(); err != nil {
		return 0, nil, coreplugin.ErrLeaseRootRevoked
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.checkLocked() != nil || h.authorityDeadline.IsZero() {
		return 0, nil, coreplugin.ErrLeaseRootRevoked
	}
	remaining := h.authorityDeadline.Sub(now())
	if remaining <= 0 {
		return 0, nil, coreplugin.ErrLeaseRootExpired
	}
	return remaining, h.ordinaryDone, nil
}

// Called under h.mu whenever ordinary-effect admission closes, including
// prepared terminal delivery. It is independent of delayed cleanup observers.
func (h *LeaseHandle) closeOrdinaryLocked() {
	if h.cancelOrdinary != nil {
		h.cancelOrdinary()
	}
}
