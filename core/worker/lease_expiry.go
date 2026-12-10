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
