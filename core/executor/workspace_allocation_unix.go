//go:build linux || darwin

package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func privateDirectoryID(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errors.New("private Git path is not a directory")
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}

// MeasureWorkspaceAllocation counts allocated 512-byte blocks with a finite
// entry/depth/context budget. Every directory is opened relative to its pinned
// parent without following symlinks. Partial observations are never totals.
func MeasureWorkspaceAllocation(ctx context.Context, root string, limit int) (bytes int64, complete bool) {
	if limit <= 0 {
		return 0, false
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, false
	}
	seen := make(map[string]bool)
	remaining := limit
	var walk func(int, int) bool
	walk = func(fd, depth int) bool {
		if fd < 0 {
			return false
		}
		file := os.NewFile(uintptr(fd), "workspace allocation")
		defer func() { _ = file.Close() }()
		var dir unix.Stat_t
		if depth > 64 || ctx.Err() != nil || unix.Fstat(fd, &dir) != nil {
			return false
		}
		key := fmt.Sprintf("%d:%d", dir.Dev, dir.Ino)
		if !seen[key] {
			if remaining == 0 {
				return false
			}
			seen[key] = true
			remaining--
			bytes += dir.Blocks * 512
		}
		for {
			entries, readErr := file.ReadDir(64)
			for _, entry := range entries {
				if ctx.Err() != nil || remaining == 0 {
					return false
				}
				var st unix.Stat_t
				if unix.Fstatat(fd, entry.Name(), &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
					return false
				}
				if st.Mode&unix.S_IFMT == unix.S_IFDIR {
					child, err := unix.Openat(fd, entry.Name(), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
					if err != nil {
						return false
					}
					var opened unix.Stat_t
					if unix.Fstat(child, &opened) != nil || opened.Dev != st.Dev || opened.Ino != st.Ino {
						_ = unix.Close(child)
						return false
					}
					if !walk(child, depth+1) {
						return false
					}
				} else {
					remaining--
					key := fmt.Sprintf("%d:%d", st.Dev, st.Ino)
					if !seen[key] {
						seen[key] = true
						bytes += st.Blocks * 512
					}
				}
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil {
				return false
			}
		}
		var after unix.Stat_t
		return unix.Fstat(fd, &after) == nil && after.Mtim == dir.Mtim && after.Ctim == dir.Ctim
	}
	complete = walk(fd, 0)
	return bytes, complete
}
