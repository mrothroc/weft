//go:build linux

package logsink

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
)

func captureIdentity(f *os.File) (fileIdentity, error) {
	var st unix.Statx_t
	if err := unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME|unix.STATX_INO|unix.STATX_TYPE, &st); err != nil {
		return fileIdentity{}, &CaptureFileIdentityError{}
	}
	if st.Mask&unix.STATX_BTIME == 0 || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fileIdentity{}, &CaptureFileIdentityError{}
	}
	return fileIdentity{Device: fmt.Sprintf("%d:%d", st.Dev_major, st.Dev_minor), Inode: st.Ino, BirthSeconds: st.Btime.Sec, BirthNanos: int64(st.Btime.Nsec)}, nil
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
