//go:build linux

package procidentity

import (
	"context"
	"fmt"
	"os"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func executionCapture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()
	return executionCaptureLinuxRows(ctx, pid, linuxStatFields, func(pid int) (string, error) {
		return os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	}, linuxBootTimeSeconds, func(ctx context.Context) error {
		timer := time.NewTimer(time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	})
}
