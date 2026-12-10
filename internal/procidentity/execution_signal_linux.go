//go:build linux

package procidentity

import (
	"context"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

func executionSignal(ctx context.Context, id execproc.ProcessIdentity) error {
	return signalWithHandle(ctx, id, identitySignalOps{
		open:  func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) },
		read:  executionCaptureTopology,
		send:  func(fd int) error { return unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0) },
		close: unix.Close,
	})
}
