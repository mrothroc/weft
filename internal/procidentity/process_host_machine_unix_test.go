//go:build unix

package procidentity

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"golang.org/x/sys/unix"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

const (
	testSystemMachineID = "/etc/machine-id"
	testDBusMachineID   = "/var/lib/dbus/machine-id"
	testOperatorHostID  = "/etc/weft/host-id"
	testMachineID       = "0123456789abcdef0123456789abcdef"
	testOtherMachineID  = "abcdef0123456789abcdef0123456789"
)

func TestLinuxProcessHostMachineSourceOrder(t *testing.T) {
	paths := []string{testSystemMachineID, testDBusMachineID, testOperatorHostID}
	for winner, path := range paths {
		t.Run(path, func(t *testing.T) {
			root := t.TempDir()
			for _, candidate := range paths[winner:] {
				value := testOtherMachineID
				if candidate == path {
					value = testMachineID
					if candidate != testOperatorHostID {
						value = " \t" + strings.ToUpper(value) + "\n"
					}
				}
				writeMachineIDFixture(t, root, candidate, value)
			}
			var attempted []string
			open := func(path string, protected bool, uid uint32) (linuxMachineIDFile, error) {
				attempted = append(attempted, path)
				if protected != (path == testOperatorHostID) {
					t.Fatalf("incorrect path protection for %s", path)
				}
				return openLinuxMachineIDFile(filepath.Join(root, path), protected, uid)
			}
			got, err := linuxMachineIdentity(t.Context(), open, testOwnerUID(t))
			if err != nil || got != testMachineID || !slices.Equal(attempted, paths[:winner+1]) {
				t.Fatalf("machine ID = %q, error = %v, attempts = %v, want %v", got, err, attempted, paths[:winner+1])
			}
		})
	}
}

func TestLinuxProcessHostMachineSourceValidation(t *testing.T) {
	for _, tc := range []struct {
		name, path, content, reason string
		change                      func(*testing.T, string)
		openErr                     error
		wrongOwner                  bool
	}{
		{name: "permission denied", openErr: fs.ErrPermission, reason: fs.ErrPermission.Error()},
		{name: "I/O error", openErr: unix.EIO, reason: unix.EIO.Error()},
		{name: "empty", content: " \t\n", reason: "empty"},
		{name: "uninitialized", content: " uninitialized\n", reason: "uninitialized"},
		{name: "malformed", content: strings.Repeat("g", 32), reason: "malformed"},
		{name: "zero", content: strings.Repeat("0", 32), reason: "all-zero"},
		{name: "system oversize", content: testMachineID + strings.Repeat(" ", 97), reason: "exceeds 128 bytes"},
		{name: "operator empty", path: testOperatorHostID, content: "\n", reason: "empty"},
		{name: "operator uninitialized", path: testOperatorHostID, content: "uninitialized\n", reason: "uninitialized"},
		{name: "operator uppercase", path: testOperatorHostID, content: strings.ToUpper(testMachineID), reason: "malformed"},
		{name: "operator trailing CR", path: testOperatorHostID, content: testMachineID + "\r", reason: "malformed"},
		{name: "operator leading space", path: testOperatorHostID, content: " " + testMachineID, reason: "malformed"},
		{name: "operator zero", path: testOperatorHostID, content: strings.Repeat("0", 32) + "\n", reason: "all-zero"},
		{name: "operator oversize", path: testOperatorHostID, content: testMachineID + "\n\n", reason: "exceeds 33 bytes"},
		{name: "wrong owner", content: testMachineID, wrongOwner: true, reason: "owner UID"},
		{name: "operator wrong directory owner", path: testOperatorHostID, content: testMachineID, wrongOwner: true, reason: "owner UID"},
		{name: "group writable file", content: testMachineID, change: changeMachineIDMode(0664), reason: "group or other write"},
		{name: "other writable file", content: testMachineID, change: changeMachineIDMode(0646), reason: "group or other write"},
		{name: "operator writable file", path: testOperatorHostID, content: testMachineID, change: changeMachineIDMode(0664), reason: "group or other write"},
		{name: "operator writable weft", path: testOperatorHostID, content: testMachineID, change: func(t *testing.T, path string) {
			changeMachineIDMode(0775)(t, filepath.Dir(path))
		}, reason: "group or other write"},
		{name: "operator writable etc", path: testOperatorHostID, content: testMachineID, change: func(t *testing.T, path string) {
			changeMachineIDMode(0757)(t, filepath.Dir(filepath.Dir(path)))
		}, reason: "group or other write"},
		{name: "operator leaf symlink", path: testOperatorHostID, content: testMachineID, change: replaceMachineIDWithSymlink},
		{name: "operator weft symlink", path: testOperatorHostID, content: testMachineID, change: func(t *testing.T, path string) {
			replaceMachineIDWithSymlink(t, filepath.Dir(path))
		}},
		{name: "operator etc symlink", path: testOperatorHostID, content: testMachineID, change: func(t *testing.T, path string) {
			replaceMachineIDWithSymlink(t, filepath.Dir(filepath.Dir(path)))
		}},
		{name: "directory", change: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0755); err != nil {
				t.Fatal(err)
			}
		}, reason: "not a regular file"},
		{name: "FIFO", change: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0644); err != nil {
				t.Fatal(err)
			}
		}, reason: "not a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := tc.path
			if path == "" {
				path = testSystemMachineID
			}
			fixture := writeMachineIDFixture(t, root, path, tc.content)
			if tc.change != nil {
				tc.change(t, fixture)
			}
			open := func(candidate string, protected bool, uid uint32) (linuxMachineIDFile, error) {
				if candidate == path {
					if tc.openErr != nil {
						return nil, tc.openErr
					}
				}
				return openLinuxMachineIDFile(filepath.Join(root, candidate), protected, uid)
			}
			uid := testOwnerUID(t)
			if tc.wrongOwner {
				uid++
			}
			got, err := linuxMachineIdentity(t.Context(), open, uid)
			if err == nil || got != "" || !strings.Contains(err.Error(), path+": ") ||
				(tc.reason != "" && !strings.Contains(err.Error(), tc.reason)) ||
				(tc.openErr != nil && !errors.Is(err, tc.openErr)) {
				t.Fatalf("invalid candidate %s gave %q, %v", path, got, err)
			}
			if path == testSystemMachineID && !tc.wrongOwner {
				writeMachineIDFixture(t, root, testDBusMachineID, testOtherMachineID)
				got, err = linuxMachineIdentity(t.Context(), open, uid)
				if err != nil || got != testOtherMachineID {
					t.Fatalf("invalid candidate vetoed a valid fallback: %q, %v", got, err)
				}
			}
		})
	}

	t.Run("system symlink and 128-byte input", func(t *testing.T) {
		root := t.TempDir()
		path := writeMachineIDFixture(t, root, testSystemMachineID, testMachineID+strings.Repeat(" ", 96))
		replaceMachineIDWithSymlink(t, path)
		got, err := linuxMachineIdentity(t.Context(), machineIDFixtureOpen(root), testOwnerUID(t))
		if err != nil || got != testMachineID {
			t.Fatalf("system symlink gave %q, %v", got, err)
		}
	})
	t.Run("operator trailing LF", func(t *testing.T) {
		root := t.TempDir()
		writeMachineIDFixture(t, root, testOperatorHostID, testMachineID+"\n")
		got, err := linuxMachineIdentity(t.Context(), machineIDFixtureOpen(root), testOwnerUID(t))
		if err != nil || got != testMachineID {
			t.Fatalf("operator ID with trailing LF gave %q, %v", got, err)
		}
	})
	t.Run("bounded descriptor reads", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			want int
		}{
			{testSystemMachineID, 129},
			{testDBusMachineID, 129},
			{testOperatorHostID, 34},
		} {
			root := t.TempDir()
			writeMachineIDFixture(t, root, tc.path, "")
			const fixtureSize = 512
			reader := strings.NewReader(strings.Repeat("a", fixtureSize))
			fixtureOpen := machineIDFixtureOpen(root)
			open := func(path string, protected bool, uid uint32) (linuxMachineIDFile, error) {
				file, err := fixtureOpen(path, protected, uid)
				if err != nil {
					return nil, err
				}
				return machineIDReadFixture{linuxMachineIDFile: file, reader: reader}, nil
			}
			got, err := linuxMachineIdentity(t.Context(), open, testOwnerUID(t))
			if got != "" || err == nil || fixtureSize-reader.Len() != tc.want {
				t.Fatalf("%s read %d bytes, want %d; value = %q, error = %v", tc.path, fixtureSize-reader.Len(), tc.want, got, err)
			}
		}
	})
	t.Run("descriptor read failure falls through", func(t *testing.T) {
		root := t.TempDir()
		writeMachineIDFixture(t, root, testSystemMachineID, testMachineID)
		writeMachineIDFixture(t, root, testDBusMachineID, testOtherMachineID)
		fixtureOpen := machineIDFixtureOpen(root)
		open := func(path string, protected bool, uid uint32) (linuxMachineIDFile, error) {
			file, err := fixtureOpen(path, protected, uid)
			if err != nil || path != testSystemMachineID {
				return file, err
			}
			return machineIDReadFixture{linuxMachineIDFile: file, reader: iotest.ErrReader(unix.EIO)}, nil
		}
		got, err := linuxMachineIdentity(t.Context(), open, testOwnerUID(t))
		if err != nil || got != testOtherMachineID {
			t.Fatalf("descriptor read failure vetoed a valid fallback: %q, %v", got, err)
		}
	})
}

type machineIDReadFixture struct {
	linuxMachineIDFile
	reader io.Reader
}

func (f machineIDReadFixture) Read(p []byte) (int, error) { return f.reader.Read(p) }

func TestLinuxProcessHostMachineSourcesUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		causes []error
	}{
		{"missing", []error{fs.ErrNotExist, fs.ErrNotExist, fs.ErrNotExist}},
		{"mixed", []error{fs.ErrPermission, unix.EIO, fs.ErrNotExist}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := []string{testSystemMachineID, testDBusMachineID, testOperatorHostID}
			var attempted []string
			open := func(path string, _ bool, _ uint32) (linuxMachineIDFile, error) {
				attempted = append(attempted, path)
				return nil, tc.causes[slices.Index(paths, path)]
			}
			noProc := func(context.Context) (string, error) {
				t.Fatal("boot or PID-view read after machine identity refusal")
				return "", nil
			}
			sources := processHostSources{
				machine: func(ctx context.Context) (string, error) { return linuxMachineIdentity(ctx, open, 0) },
				boot:    noProc, view: noProc,
			}
			got, err := processHostIdentityFromSources(t.Context(), sources)
			if got != (public.ProcessHostIdentity{}) || err == nil || !slices.Equal(attempted, paths) {
				t.Fatalf("identity = %+v, error = %v, attempts = %v", got, err, attempted)
			}
			want := "native process host source unavailable: "
			var reasons []string
			for i, cause := range tc.causes {
				if !errors.Is(err, cause) {
					t.Errorf("error lost cause %v: %v", cause, err)
				}
				reasons = append(reasons, paths[i]+": "+cause.Error())
			}
			if want += strings.Join(reasons, "; "); err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestLinuxProcessHostMachineSourceCancellation(t *testing.T) {
	for _, beforeOpen := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		attempts := 0
		open := func(string, bool, uint32) (linuxMachineIDFile, error) {
			attempts++
			cancel()
			return nil, fs.ErrNotExist
		}
		wantAttempts := 1
		if beforeOpen {
			cancel()
			wantAttempts = 0
		}
		got, err := linuxMachineIdentity(ctx, open, 0)
		cancel()
		if got != "" || !errors.Is(err, context.Canceled) || attempts != wantAttempts {
			t.Fatalf("canceled probe gave %q, %v after %d attempts, want %d", got, err, attempts, wantAttempts)
		}
	}
}

func TestLinuxProcessHostMachineSourceTransition(t *testing.T) {
	root := t.TempDir()
	writeMachineIDFixture(t, root, testOperatorHostID, testMachineID)
	sources := processHostSources{
		machine: func(ctx context.Context) (string, error) {
			return linuxMachineIdentity(ctx, machineIDFixtureOpen(root), testOwnerUID(t))
		},
		boot: func(context.Context) (string, error) { return "11111111-1111-4111-8111-111111111111", nil },
		view: func(context.Context) (string, error) { return "pid:[1234]", nil },
	}
	probe := func() public.ProcessHostIdentity {
		t.Helper()
		got, err := processHostIdentityFromSources(t.Context(), sources)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	fallback := probe()
	writeMachineIDFixture(t, root, testSystemMachineID, strings.ToUpper(testMachineID)+"\n")
	if got := probe(); got != fallback {
		t.Fatalf("matching system ID changed identity: %+v to %+v", fallback, got)
	}
	writeMachineIDFixture(t, root, testSystemMachineID, testOtherMachineID)
	if got := probe(); got.ScopeID == fallback.ScopeID || got.BootID == fallback.BootID ||
		got.DerivationVersion != fallback.DerivationVersion {
		t.Fatalf("disagreeing system ID did not fence both digests with the same derivation: %+v to %+v", fallback, got)
	}
}

func writeMachineIDFixture(t *testing.T, root, path, value string) string {
	t.Helper()
	fixture := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(fixture), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture, []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func changeMachineIDMode(mode fs.FileMode) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
}

func replaceMachineIDWithSymlink(t *testing.T, path string) {
	t.Helper()
	target := path + ".target"
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func machineIDFixtureOpen(root string) func(string, bool, uint32) (linuxMachineIDFile, error) {
	return func(path string, protected bool, uid uint32) (linuxMachineIDFile, error) {
		return openLinuxMachineIDFile(filepath.Join(root, path), protected, uid)
	}
}

// testOwnerUID returns the UID that owns files the test creates, read from a
// fresh temporary directory so no int-to-uint32 conversion is needed.
func testOwnerUID(t *testing.T) uint32 {
	t.Helper()
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("owner UID unavailable")
	}
	return stat.Uid
}
