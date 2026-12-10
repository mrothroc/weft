//go:build linux || darwin

package executor

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// RetainedSessionDir pins the retained directory for host-owned native session
// preparation. The engine still receives an absolute filename and runs as the same
// OS user: this is not a sandbox against a same-user process renaming the tree
// after hand-off.
type RetainedSessionDir struct {
	fd   int
	path string
}

// CheckRetainedSessionDirectory validates the existing components below source
// without following symlinks and without creating anything. Missing trailing
// components are allowed: they are directories not yet created.
func CheckRetainedSessionDirectory(source, runID, directory string) error {
	d, err := walkRetainedSessionDirectory(source, runID, directory, false, true, nil)
	if err != nil {
		return err
	}
	return errors.Join(d.Verify(), d.Close())
}

// OpenRetainedSessionDirectory walks .weft, run-sessions and the derived segment
// relative to held descriptors with O_NOFOLLOW, creating missing components 0700
// only when create is set. Every component must exist otherwise. The result is
// verified private and owned.
func OpenRetainedSessionDirectory(source, runID, directory string, create bool) (*RetainedSessionDir, error) {
	return openRetainedSessionDirectory(source, runID, directory, create, nil)
}

func openRetainedSessionDirectory(source, runID, directory string, create bool, beforeOpen func(string)) (*RetainedSessionDir, error) {
	d, err := walkRetainedSessionDirectory(source, runID, directory, create, false, beforeOpen)
	if err != nil {
		return nil, err
	}
	if err = errors.Join(d.Verify(), d.private()); err != nil {
		return nil, errors.Join(err, d.Close())
	}
	return d, nil
}

func walkRetainedSessionDirectory(source, runID, directory string, create, allowMissing bool, beforeOpen func(string)) (*RetainedSessionDir, error) {
	if err := ValidateRetainedSessionDirectory(source, runID, directory); err != nil {
		return nil, err
	}
	if physical, err := filepath.EvalSymlinks(source); err != nil || physical != source {
		return nil, retainedSessionRefusal(errors.Unwrap(err))
	}
	fd, err := unix.Open(source, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, retainedSessionRefusal(err)
	}
	d := &RetainedSessionDir{fd: fd, path: source}
	for _, part := range []string{".weft", "run-sessions", filepath.Base(directory)} {
		if create {
			if err = unix.Mkdirat(d.fd, part, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
				return nil, errors.Join(retainedSessionRefusal(err), d.Close())
			}
		}
		if beforeOpen != nil {
			beforeOpen(part)
		}
		next, err := unix.Openat(d.fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) && allowMissing {
			return d, nil
		}
		if err != nil {
			return nil, errors.Join(retainedSessionRefusal(err), d.Close())
		}
		if err = unix.Close(d.fd); err != nil {
			_ = unix.Close(next)
			d.fd = -1
			return nil, retainedSessionRefusal(err)
		}
		d.fd, d.path = next, filepath.Join(d.path, part)
	}
	return d, nil
}

// Verify checks that the absolute name still resolves, without aliases, to the
// pinned directory. Call it again immediately before handing a path to an engine.
func (d *RetainedSessionDir) Verify() error {
	if physical, err := filepath.EvalSymlinks(d.path); err != nil || physical != d.path {
		return retainedSessionRefusal(errors.Unwrap(err))
	}
	var opened, named unix.Stat_t
	if err := unix.Fstat(d.fd, &opened); err != nil {
		return retainedSessionRefusal(err)
	}
	if err := unix.Lstat(d.path, &named); err != nil {
		return retainedSessionRefusal(err)
	}
	if opened.Dev != named.Dev || opened.Ino != named.Ino {
		return retainedSessionRefusal(nil)
	}
	return nil
}

func (d *RetainedSessionDir) private() error {
	var st unix.Stat_t
	if err := unix.Fstat(d.fd, &st); err != nil {
		return retainedSessionRefusal(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0o777 != 0o700 || int(st.Uid) != os.Geteuid() {
		return retainedSessionRefusal(nil)
	}
	return nil
}

// CreateFile exclusively creates a private file directly in the pinned directory,
// without following a symlink at name, and returns its absolute path.
func (d *RetainedSessionDir) CreateFile(name string) (string, error) {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return "", retainedSessionRefusal(nil)
	}
	if err := errors.Join(d.Verify(), d.private()); err != nil {
		return "", err
	}
	fd, err := unix.Openat(d.fd, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return "", retainedSessionRefusal(err)
	}
	if err = unix.Close(fd); err != nil {
		return "", retainedSessionRefusal(err)
	}
	if err = d.Verify(); err != nil {
		return "", err
	}
	return filepath.Join(d.path, name), nil
}

func (d *RetainedSessionDir) Close() error {
	if d == nil || d.fd < 0 {
		return nil
	}
	fd := d.fd
	d.fd = -1
	return unix.Close(fd)
}
