//go:build !darwin && !linux

package procidentity

import (
	"context"

	"wefthq.dev/weft/core/execproc"
)

func executionCapture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return executionCaptureWith(ctx, pid, Capture, executionCaptureTopology)
}
