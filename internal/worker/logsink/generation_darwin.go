//go:build darwin

package logsink

import (
	"golang.org/x/sys/unix"
	"os"
	"strconv"
	"syscall"
)

func captureIdentity(f *os.File) (fileIdentity, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return fileIdentity{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Birthtimespec.Sec == 0 {
		return fileIdentity{}, &CaptureFileIdentityError{}
	}
	return fileIdentity{Device: strconv.FormatInt(int64(st.Dev), 10), Inode: st.Ino, BirthSeconds: st.Birthtimespec.Sec, BirthNanos: st.Birthtimespec.Nsec}, nil
}
func openReadNoFollow(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, &CaptureFileIdentityError{}
	}
	return f, nil
}
