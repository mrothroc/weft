package cliartifact

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime/debug"
	"unsafe"

	"golang.org/x/sys/unix"
)

func mapLiveFile(file *os.File, size int) []byte {
	if size == 0 {
		return nil
	}
	var fs unix.Statfs_t
	fd := int(file.Fd())
	if unix.Fstatfs(fd, &fs) != nil || fs.Type != unix.EXT4_SUPER_MAGIC {
		return nil
	}
	view, _ := unix.Mmap(fd, 0, size, unix.PROT_READ, unix.MAP_SHARED)
	return view
}

func unmapLiveFile(view []byte) {
	_ = unix.Munmap(view)
}

func equalLiveBytes(view, expected []byte) (equal bool, err error) {
	start := uintptr(unsafe.Pointer(unsafe.SliceData(view))) // #nosec G103 -- compare a reported fault address to the live view bounds without dereferencing it.
	previous := debug.SetPanicOnFault(true)
	defer func() {
		debug.SetPanicOnFault(previous)
		if fault := recover(); fault != nil {
			if addressed, ok := fault.(interface{ Addr() uintptr }); ok && addressed.Addr()-start < uintptr(len(view)) {
				equal, err = false, errMappedInput
				return
			}
			panic(fault)
		}
	}()
	return bytes.Equal(view, expected), nil
}

func openSourceChild(dir *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// A mapped hit needs a current open but no Go File wrapper for its contents.
func (f *sourceByteFile) compareView(dir *os.File, path string) (handled, equal bool, err error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if f.view == nil {
		return false, false, nil
	}
	var fd int
	if dir == nil {
		// #nosec G704 -- read-only open of the same Git-selected path as the authoritative pass.
		fd, err = unix.Open(filepath.Join(path, f.name), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	} else {
		fd, err = unix.Openat(int(dir.Fd()), f.name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	}
	if err != nil {
		return true, false, err
	}
	defer func() { _ = unix.Close(fd) }()
	equal, err = equalLiveBytes(f.view, f.expected)
	if err != nil {
		return true, false, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return true, false, err
	}
	key := digestIdentity{st.Dev, st.Ino, st.Size, st.Mtim.Nano(), st.Ctim.Nano()}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || key != f.key {
		return true, false, nil
	}
	if !equal {
		return true, false, unsupported("source changed after context capture")
	}
	return true, true, nil
}
