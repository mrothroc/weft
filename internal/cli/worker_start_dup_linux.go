//go:build linux

package cli

import "golang.org/x/sys/unix"

// dupTo points newfd at the same open file description as oldfd, used by the
// headless worker to redirect stdout/stderr (fds 1 and 2) onto the log-sink
// pipe's write end. It uses dup3 (flags 0) — the modern linux syscall that
// golang.org/x/sys/unix also aliases Dup2 to. dup3 returns EINVAL when
// oldfd == newfd, so we short-circuit that as a no-op.
//
// Blocking writes preserve ordinary output backpressure. The reader belongs
// to a separate collector process, never a goroutine in the worker runtime.
// Collector loss yields EPIPE/SIGPIPE and invokes headless cancellation/drain.
// This fd helper alone provides no liveness guarantee.
func dupTo(oldfd, newfd int) error {
	if oldfd == newfd {
		return nil
	}
	if err := unix.Dup3(oldfd, newfd, 0); err != nil {
		return err
	}
	return unix.SetNonblock(newfd, false)
}
