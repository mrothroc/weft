//go:build !darwin && !linux

package cli

import "fmt"

// dupTo is unsupported on platforms without a dup2/dup3 syscall binding. The
// headless (`-d`) worker relies on fd redirection to capture output through the
// redacting log sink; rather than silently run un-captured, we fail loudly so a
// detached worker is never a black box on an unsupported OS. Foreground
// `weft worker start` does not call dupTo and is unaffected.
func dupTo(oldfd, newfd int) error {
	return fmt.Errorf("headless worker capture (fd redirect) is unsupported on this platform")
}
