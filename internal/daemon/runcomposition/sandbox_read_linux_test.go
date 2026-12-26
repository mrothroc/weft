package runcomposition_test

import (
	"math"
	"os"
	"runtime"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func confineJournalReader(t *testing.T, roots, args []string) ([]string, bool) {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 || abi < 3 {
		return nil, false
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prefix := append([]string{binary, "-test.run=^TestJournalLandlockChild$", "--"}, roots...)
	return append(append(prefix, "--"), args...), true
}

// Apply filesystem write restrictions on the thread that execs the fake.
// The test runner itself must retain access to clean up its temporary files.
func TestJournalLandlockChild(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" {
		return
	}
	args := os.Args[3:]
	split := slices.Index(args, "--")
	if split < 1 || split+1 >= len(args) {
		t.Fatal("missing reader command")
	}
	runtime.LockOSThread()
	const writes = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_SYM |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_REFER
	attr := unix.LandlockRulesetAttr{Access_fs: writes}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr.Access_fs), 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	for _, path := range append(slices.Clone(args[:split]), os.DevNull) {
		flags, access := unix.O_PATH|unix.O_CLOEXEC|unix.O_DIRECTORY, uint64(writes)
		if path == os.DevNull {
			flags = unix.O_PATH | unix.O_CLOEXEC
			access = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE
		}
		parent, err := unix.Open(path, flags, 0)
		if os.IsNotExist(err) {
			continue // Retired Git metadata and lint cache.
		}
		if err != nil {
			t.Fatal(err)
		}
		if parent < 0 || parent > math.MaxInt32 {
			t.Fatalf("invalid Landlock parent descriptor %d", parent)
		}
		// #nosec G115 -- The descriptor is range checked against MaxInt32 above.
		rule := unix.LandlockPathBeneathAttr{Parent_fd: int32(parent), Allowed_access: access}
		_, _, errno = unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
		if errno != 0 {
			t.Fatal(errno)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		t.Fatal(errno)
	}
	cmd := args[split+1:]
	t.Fatal(unix.Exec(cmd[0], cmd, os.Environ()))
}
