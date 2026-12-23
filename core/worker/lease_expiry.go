package worker

import (
	"errors"
	"time"
	"wefthq.dev/weft/core/executor"
)

// expireConfirmedAuthority covers scheduler-delayed watchdog dispatch. The loss
// winner rechecks the current deadline under the same lock as acknowledgment,
// so a concurrently renewed grant cannot be revoked using an old snapshot.
func (h *LeaseHandle) expireConfirmedAuthority() {
	h.mu.Lock()
	now := time.Now
	if h.authorityNow != nil {
		now = h.authorityNow
	}
	expired := (h.state == leaseActive || h.state == leaseSettling) && !h.authorityDeadline.IsZero() && !now().Before(h.authorityDeadline)
	h.mu.Unlock()
	if expired {
		h.loseRenewal(executor.LeaseLossExpired, errors.New("confirmed lease deadline expired before effect admission"))
	}
}

// TerminalAuthorityDeadline snapshots the independent bounds hidden by the
// handle's shutdown-detached context. Prepare rechecks under the settlement lock.
func (h *LeaseHandle) TerminalAuthorityDeadline() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	deadline, _ := h.parent.Deadline()
	return h.terminalAuthorityDeadlineLocked(deadline)
}

func (h *LeaseHandle) terminalAuthorityDeadlineLocked(deadline time.Time) time.Time {
	if h.authorityDeadline.IsZero() {
		if h.renewal != nil {
			return time.Now()
		}
		return deadline
	}
	expiry := h.authorityDeadline
	if h.authorityNow != nil {
		now := time.Now()
		expiry = now.Add(expiry.Sub(h.authorityNow()))
	}
	return minDeliveryDeadline(deadline, expiry)
}
