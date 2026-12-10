//go:build darwin || linux

package main

import (
	"math"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

func fileStamp(path string) (homeEntry, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return homeEntry{}, err
	}
	kind := "special"
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		kind = "file"
	case unix.S_IFDIR:
		kind = "directory"
	case unix.S_IFLNK:
		kind = "symlink"
	case unix.S_IFIFO:
		kind = "fifo"
	case unix.S_IFSOCK:
		kind = "socket"
	case unix.S_IFCHR:
		kind = "character_device"
	case unix.S_IFBLK:
		kind = "block_device"
	}
	// Darwin dev_t is a signed kernel bitfield; keep its unsigned bits, as
	// runtimepath.statIdentity does.
	device := uint64(stat.Dev) // #nosec G115 -- preserve the kernel device bits; normalize Darwin below.
	if runtime.GOOS == "darwin" {
		device &= math.MaxUint32
	}
	return homeEntry{
		Type: kind, Mode: uint32(stat.Mode) & 07777, UID: stat.Uid, GID: stat.Gid,
		Size: stat.Size, Device: device, Inode: stat.Ino,
		MTime: time.Unix(stat.Mtim.Unix()).UTC(), CTime: time.Unix(stat.Ctim.Unix()).UTC(),
	}, nil
}
