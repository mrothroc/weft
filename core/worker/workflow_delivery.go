package worker

import (
	"context"
	"errors"
	"time"
	"wefthq.dev/weft/core/executor"
)

func (h *LeaseHandle) SelectTerminalNotificationFailure(ctx context.Context, payload executor.TerminalPayload) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.delivery
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if d == nil || ctx.Value(deliveryCapabilityKey{}) != d || !ok || !binding.Equal(h.binding) || !time.Now().Before(d.deadline) || d.outcome.NotificationFailure == nil || d.index != 0 || d.reportInFlight || d.notificationErr == nil || payload.Kind != executor.TerminalReportFail {
		return errors.New("notification fallback was not prepared")
	}
	d.notificationFallback = &payload
	return nil
}
