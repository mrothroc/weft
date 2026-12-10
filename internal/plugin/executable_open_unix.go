//go:build darwin || linux

package plugin

import (
	"golang.org/x/sys/unix"
	"os"
)

// Pin the resolved leaf without following a replacement link or blocking on a
// substituted FIFO. The inventory subsequently requires a regular file.
func openExecutableImage(root *os.Root, leaf string) (*os.File, error) {
	return root.OpenFile(leaf, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}
