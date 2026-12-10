//go:build unix

package docregions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

func acquireRegistryLock(ctx context.Context, root string, exclusive bool) (func(), *Finding) {
	path := filepath.Join(root, filepath.FromSlash(RegistryPath))
	f, err := os.Open(path)
	if err != nil {
		finding := operationalFinding(
			"registry_unreadable", RegistryPath, "", fmt.Sprintf("Cannot open generator registry for locking: %v", err),
			"Create and commit a readable .weft/doc-generators.yaml, then retry.",
		)
		return nil, &finding
	}
	fd := int(f.Fd()) //nolint:gosec // Unix file descriptors fit in int.
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	for {
		err = unix.Flock(fd, mode|unix.LOCK_NB)
		if err == nil {
			return func() {
				_ = unix.Flock(fd, unix.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = f.Close()
			finding := operationalFinding(
				"lock_failed", RegistryPath, "", fmt.Sprintf("Cannot acquire repository doc-region lock: %v", err),
				"Check file permissions and retry.",
			)
			return nil, &finding
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			finding := operationalFinding(
				"lock_cancelled", RegistryPath, "", fmt.Sprintf("Waiting for repository doc-region lock was cancelled: %v", ctx.Err()),
				"Retry after the other sync or verify operation completes.",
			)
			return nil, &finding
		case <-time.After(25 * time.Millisecond):
		}
	}
}
