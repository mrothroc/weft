package execproc

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// WriteExecutable creates or truncates path and writes data with the fork
// protection described by WriteExecutableFile.
func WriteExecutable(path string, data []byte, perm os.FileMode) error {
	return WriteExecutableFile(func() (*os.File, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	}, bytes.NewReader(data))
}

// WriteExecutableIn is WriteExecutable confined to root. It truncates an
// existing file, creates a missing one exclusively, and reopens once if a
// concurrent creator won; a dangling leaf symlink is refused, not followed.
func WriteExecutableIn(root *os.Root, name string, data []byte, perm os.FileMode) error {
	return WriteExecutableFile(func() (*os.File, error) {
		return openExecutableIn(root, name, perm)
	}, bytes.NewReader(data))
}

func openExecutableIn(root *os.Root, name string, perm os.FileMode) (*os.File, error) {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	if !errors.Is(err, fs.ErrNotExist) {
		return file, err
	}
	file, err = root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if !errors.Is(err, fs.ErrExist) {
		return file, err
	}
	return root.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
}

// WriteExecutableFile holds syscall.ForkLock from open through close so a
// concurrent fork cannot inherit the writable descriptor and cause ETXTBSY
// at exec (https://github.com/golang/go/issues/22315).
// The opener and reader must not start subprocesses. syscall.ForkLock is
// declared on every platform, including Windows, where it is unused.
func WriteExecutableFile(open func() (*os.File, error), src io.Reader) (err error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	file, err := open()
	if err != nil {
		return err
	}
	defer func() {
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	}()

	_, err = io.Copy(file, src)
	return err
}
