//go:build unix

package procidentity

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"

	"golang.org/x/sys/unix"
)

const processHostFailurePrefix = "native process host source unavailable: "

func TestLinuxTypedMachineIdentityReasons(t *testing.T) {
	for _, tc := range []struct {
		name, path, content, oldReason string
		entry                          MachineIdentitySource
		openErr                        error
		wrap                           func(linuxMachineIDFile) linuxMachineIDFile
		change                         func(*testing.T, string)
	}{
		{name: "missing", oldReason: fs.ErrNotExist.Error(), entry: MachineIdentitySource{Reason: MachineIdentityNotExist}, openErr: fs.ErrNotExist},
		{name: "permission", oldReason: fs.ErrPermission.Error(), entry: MachineIdentitySource{Reason: MachineIdentityPermission}, openErr: fs.ErrPermission},
		{name: "open_errno", oldReason: unix.EIO.Error(), entry: MachineIdentitySource{Reason: MachineIdentityOpenErrno, Errno: uint16(unix.EIO)}, openErr: unix.EIO},
		{name: "read_errno", oldReason: unix.EIO.Error(), entry: MachineIdentitySource{Reason: MachineIdentityReadErrno, Errno: uint16(unix.EIO)},
			wrap: func(file linuxMachineIDFile) linuxMachineIDFile {
				return machineIDReadFixture{linuxMachineIDFile: file, reader: iotest.ErrReader(unix.EIO)}
			}},
		{name: "stat_errno", oldReason: unix.EIO.Error(), entry: MachineIdentitySource{Reason: MachineIdentityStatErrno, Errno: uint16(unix.EIO)},
			wrap: func(file linuxMachineIDFile) linuxMachineIDFile {
				return diagnosticStatFile{linuxMachineIDFile: file, err: unix.EIO}
			}},
		{name: "empty", oldReason: "empty machine identity", entry: MachineIdentitySource{Reason: MachineIdentityEmpty}},
		{name: "uninitialized", content: "uninitialized\n", oldReason: "uninitialized machine identity", entry: MachineIdentitySource{Reason: MachineIdentityUninitialized}},
		{name: "malformed", content: "abc", oldReason: "malformed machine identity", entry: MachineIdentitySource{Reason: MachineIdentityMalformed}},
		{name: "invalid_hex", content: strings.Repeat("g", 32), oldReason: "malformed machine identity: " + hex.InvalidByteError('g').Error(),
			entry: MachineIdentitySource{Reason: MachineIdentityInvalidHex, InvalidByte: 'g'}},
		{name: "zero", content: strings.Repeat("0", 32), oldReason: "all-zero machine identity", entry: MachineIdentitySource{Reason: MachineIdentityZero}},
		{name: "byte_limit", content: strings.Repeat("a", 129), oldReason: "content exceeds 128 bytes", entry: MachineIdentitySource{Reason: MachineIdentityTooLong, ByteLimit: 128}},
		{name: "operator_byte_limit", path: testOperatorHostID, content: strings.Repeat("a", 34), oldReason: "content exceeds 33 bytes", entry: MachineIdentitySource{Reason: MachineIdentityTooLong, ByteLimit: 33}},
		{name: "not_regular", oldReason: "not a regular file", entry: MachineIdentitySource{Reason: MachineIdentityNotRegular},
			wrap: func(file linuxMachineIDFile) linuxMachineIDFile {
				return diagnosticStatFile{linuxMachineIDFile: file, mode: fs.ModeDir}
			}},
		{name: "owner_unavailable", oldReason: "owner UID unavailable", entry: MachineIdentitySource{Reason: MachineIdentityOwnerUnavailable},
			wrap: func(file linuxMachineIDFile) linuxMachineIDFile {
				return diagnosticStatFile{linuxMachineIDFile: file}
			}},
		{name: "owner_mismatch", content: testMachineID, entry: MachineIdentitySource{Reason: MachineIdentityOwnerMismatch}},
		{name: "writable", content: testMachineID, oldReason: "group or other write permissions set", entry: MachineIdentitySource{Reason: MachineIdentityWritable},
			change: changeMachineIDMode(0664)},
		{name: "operator_directory_open", path: testOperatorHostID, oldReason: "open directory weft: " + unix.ENOTDIR.Error(),
			entry: MachineIdentitySource{Reason: MachineIdentityOpenErrno, Directory: "weft", Errno: uint16(unix.ENOTDIR)}},
		{name: "other", oldReason: "machine identity source failed", entry: MachineIdentitySource{Reason: MachineIdentityOther},
			openErr: errors.New("private arbitrary cause\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.path
			if path == "" {
				path = testSystemMachineID
			}
			root := t.TempDir()
			file := writeMachineIDFixture(t, root, path, tc.content)
			if tc.change != nil {
				tc.change(t, file)
			}
			entry, oldReason := tc.entry, tc.oldReason
			entry.Path = path
			uid := testOwnerUID(t)
			if entry.Reason == MachineIdentityOwnerMismatch {
				entry.OwnerUID, entry.WantedUID = uid, uid+1
				uid++
				oldReason = fmt.Sprintf("owner UID %d, want %d", entry.OwnerUID, entry.WantedUID)
			}
			open := func(candidate string, _ bool, _ uint32) (linuxMachineIDFile, error) {
				if candidate != path {
					return nil, fs.ErrNotExist
				}
				if tc.name == "operator_directory_open" {
					// A non-directory leaf under a test-owned descriptor gives a real openat errno.
					parent := t.TempDir()
					writeMachineIDFixture(t, parent, "weft", "")
					dir, err := os.Open(parent)
					if err != nil {
						return nil, err
					}
					defer func() { _ = dir.Close() }()
					return openLinuxMachineIDDir(int(dir.Fd()), "weft", uid)
				}
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				f, err := os.Open(file)
				if err != nil {
					return nil, err
				}
				if tc.wrap != nil {
					return tc.wrap(f), nil
				}
				return f, nil
			}
			sources := processHostSources{machine: func(ctx context.Context) (string, error) {
				return linuxMachineIdentity(ctx, open, uid)
			}, boot: hostSource("boot"), view: hostSource("view")}
			_, err := processHostIdentityFromSources(t.Context(), sources)

			var entries []MachineIdentitySource
			var reasons []string
			for _, source := range []string{testSystemMachineID, testDBusMachineID, testOperatorHostID} {
				if source == path {
					entries = append(entries, entry)
					reasons = append(reasons, source+": "+oldReason)
				} else {
					entries = append(entries, MachineIdentitySource{Path: source, Reason: MachineIdentityNotExist})
					reasons = append(reasons, source+": "+fs.ErrNotExist.Error())
				}
			}
			wantText := processHostFailurePrefix + strings.Join(reasons, "; ")
			wantLocal := wantText
			if tc.name == "other" {
				// The local aggregate still uses its original one-line error text.
				wantLocal = strings.Replace(wantLocal, oldReason, "private arbitrary cause ", 1)
			}
			if err == nil || err.Error() != wantLocal {
				t.Errorf("local diagnostic = %v, want %q", err, wantLocal)
			}
			assertTypedMachineIdentity(t, err, MachineIdentityDiagnostic{Sources: entries}, wantText)
		})
	}
}

func assertTypedMachineIdentity(t *testing.T, err error, want MachineIdentityDiagnostic, oldText string) {
	t.Helper()
	// Rendering the independent value pins the formatter even when the error and formatter share code.
	if got := want.Format(); got != oldText {
		t.Errorf("formatted diagnostic = %q, want %q", got, oldText)
	}
	var typed *MachineIdentityDiagnostic
	if !errors.As(err, &typed) {
		t.Fatalf("errors.As did not recover the machine diagnostic from %v", err)
	}
	if !reflect.DeepEqual(typed.Sources, want.Sources) {
		t.Errorf("typed sources = %+v, want %+v", typed.Sources, want.Sources)
	}
	if got := typed.Format(); got != oldText {
		t.Errorf("recovered diagnostic = %q, want %q", got, oldText)
	}
}

type diagnosticStatFile struct {
	linuxMachineIDFile
	err  error
	mode fs.FileMode
}

func (f diagnosticStatFile) Stat() (fs.FileInfo, error) {
	info, err := f.linuxMachineIDFile.Stat()
	if err != nil {
		return nil, err
	}
	return diagnosticStatInfo{FileInfo: info, mode: f.mode}, f.err
}

type diagnosticStatInfo struct {
	fs.FileInfo
	mode fs.FileMode
}

func (i diagnosticStatInfo) Mode() fs.FileMode { return i.mode }
func (i diagnosticStatInfo) Sys() any          { return nil }
