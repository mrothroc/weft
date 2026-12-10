//go:build unix

package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

func openFleetFile(path string, private bool) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	denied := uint32(0o022)
	if private {
		denied = 0o077
	}
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG ||
		uint32(stat.Mode)&denied != 0 || int(stat.Uid) != os.Geteuid() {
		_ = file.Close()
		return nil, errFleetConfig
	}
	return file, nil
}
