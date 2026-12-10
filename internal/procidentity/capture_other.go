//go:build !darwin

package procidentity

import (
	"context"
	"time"
)

func capture(ctx context.Context, pid int) (Identity, error) {
	return captureWithWait(ctx, pid, Probe, waitCaptureState)
}

func waitCaptureState(ctx context.Context) error {
	timer := time.NewTimer(25 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
