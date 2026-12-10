//go:build unix

package hostlifetime

import (
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// consume removes the boot key and original inherited descriptor before any
// initialization can spawn helpers. Only a CLOEXEC duplicate stays with us.
func consume() (*os.File, error) {
	value := os.Getenv(Env)
	if err := os.Unsetenv(Env); err != nil {
		return nil, err
	}
	if value == "" {
		return nil, nil
	}
	fd, err := strconv.Atoi(value)
	if err != nil || fd < 3 {
		return nil, fmt.Errorf("invalid %s descriptor", Env)
	}
	inherited := os.NewFile(uintptr(fd), "inherited-host-lifetime")
	if inherited == nil {
		return nil, fmt.Errorf("invalid %s descriptor", Env)
	}
	defer func() { _ = inherited.Close() }()
	info, err := inherited.Stat()
	if err != nil {
		return nil, fmt.Errorf("host lifetime descriptor: %w", err)
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		return nil, fmt.Errorf("host lifetime descriptor is not a pipe")
	}
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil {
		return nil, err
	}
	if flags&unix.O_ACCMODE != unix.O_RDONLY {
		return nil, fmt.Errorf("host lifetime descriptor is not read-only")
	}
	duplicate, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, fmt.Errorf("duplicate host lifetime descriptor: %w", err)
	}
	if duplicate < 0 {
		return nil, fmt.Errorf("invalid duplicated lifetime descriptor")
	}
	// Inherited descriptors are blocking. Register a nonblocking descriptor with
	// the Go poller so Close unblocks an outstanding monitor read during normal exit.
	if err := unix.SetNonblock(duplicate, true); err != nil {
		_ = unix.Close(duplicate)
		return nil, err
	}
	return os.NewFile(uintptr(duplicate), "host-lifetime"), nil
}
