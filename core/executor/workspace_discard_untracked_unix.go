//go:build linux || darwin

package executor

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func readDiscardUntracked(root string, member discardMember, appendMember func(discardMember, func(io.Writer) error) error) error {
	name := string(member.PathBytes)
	if !filepath.IsLocal(name) || path.Clean(name) != name || name == "." {
		return errors.New("untracked path is unsafe or names an embedded repository")
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		if strings.EqualFold(part, ".git") {
			return errors.New("untracked path includes Git metadata")
		}
	}
	rootFD, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open untracked evidence root: %w", err)
	}
	defer func() { _ = unix.Close(rootFD) }()
	parents, leaf := parts[:len(parts)-1], parts[len(parts)-1]
	parent, err := openArtifactDirectoryAt(rootFD, parents)
	if err != nil {
		return fmt.Errorf("resolve untracked evidence parent: %w", err)
	}
	defer func() { _ = unix.Close(parent) }()
	var initial unix.Stat_t
	if err := unix.Fstatat(parent, leaf, &initial, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("stat untracked evidence entry: %w", err)
	}
	member.Mode = uint32(initial.Mode) & 07777
	switch initial.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		if initial.Nlink != 1 {
			return errors.New("untracked hard links require independent preservation")
		}
		member.Kind = "file"
	case unix.S_IFLNK:
		member.Kind = "symlink"
	default:
		return errors.New("unsupported untracked file type")
	}
	if err := appendMember(member, func(out io.Writer) error {
		if member.Kind == "symlink" {
			return copyDiscardSymlink(parent, leaf, out)
		}
		return copyDiscardRegular(parent, leaf, initial, out)
	}); err != nil {
		return err
	}
	current, err := openArtifactDirectoryAt(rootFD, parents)
	if err != nil {
		return fmt.Errorf("recheck untracked evidence parent: %w", err)
	}
	defer func() { _ = unix.Close(current) }()
	var final, rootHeld, rootLinked unix.Stat_t
	if err := errors.Join(unix.Fstatat(current, leaf, &final, unix.AT_SYMLINK_NOFOLLOW), unix.Fstat(rootFD, &rootHeld), unix.Lstat(root, &rootLinked)); err != nil {
		return fmt.Errorf("recheck untracked evidence identity: %w", err)
	}
	if !sameDiscardEntry(initial, final) || rootHeld.Dev != rootLinked.Dev || rootHeld.Ino != rootLinked.Ino {
		return errors.New("untracked evidence entry changed during capture")
	}
	return nil
}

func sameDiscardEntry(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Nlink == b.Nlink && a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func copyDiscardRegular(parent int, leaf string, initial unix.Stat_t, out io.Writer) error {
	if initial.Size < 0 || initial.Size > MaxWorkspaceDiscardEvidenceBytes {
		return errDiscardEvidenceSize
	}
	fd, err := unix.Openat(parent, leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open untracked evidence file: %w", err)
	}
	file := os.NewFile(uintptr(fd), leaf)
	defer func() { _ = file.Close() }()
	var before, after unix.Stat_t
	if err := unix.Fstat(fd, &before); err != nil {
		return fmt.Errorf("stat opened untracked evidence file: %w", err)
	}
	if !sameDiscardEntry(initial, before) {
		return errors.New("untracked file changed before capture")
	}
	n, err := io.Copy(out, io.LimitReader(file, initial.Size+1))
	if err != nil {
		return err
	}
	if err := unix.Fstat(fd, &after); err != nil {
		return fmt.Errorf("recheck opened untracked evidence file: %w", err)
	}
	if n != initial.Size || !sameDiscardEntry(before, after) {
		return errors.New("untracked file changed during capture")
	}
	return nil
}

func copyDiscardSymlink(parent int, leaf string, out io.Writer) error {
	data := make([]byte, 4096)
	n, err := unix.Readlinkat(parent, leaf, data)
	if err != nil {
		return fmt.Errorf("read untracked symlink evidence: %w", err)
	}
	if n >= len(data) {
		return errors.New("untracked symlink target exceeds capture bound")
	}
	_, err = out.Write(data[:n])
	return err
}
