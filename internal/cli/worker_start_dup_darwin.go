//go:build darwin

package cli

import "golang.org/x/sys/unix"

// dupTo points newfd at the same open file description as oldfd (dup2
// semantics), used by the headless worker to redirect stdout/stderr (fds 1 and
// 2) onto the log-sink pipe's write end. A no-op when the fds are already equal:
// dup2 tolerates equal fds, but we short-circuit for parity with the linux dup3
// path, which returns EINVAL on equal fds.
//
// Blocking writes preserve ordinary output backpressure. The reader belongs
// to a separate collector process, never a goroutine in the worker runtime.
// Collector loss yields EPIPE/SIGPIPE and invokes headless cancellation/drain.
// This fd helper alone provides no liveness guarantee.
func dupTo(oldfd, newfd int) error {
	if oldfd == newfd {
		return nil
	}
	if err := unix.Dup2(oldfd, newfd); err != nil {
		return err
	}
	return unix.SetNonblock(newfd, false)
}
