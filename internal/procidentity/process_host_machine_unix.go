//go:build unix

package procidentity

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type linuxMachineIDFile interface {
	io.ReadCloser
	Stat() (fs.FileInfo, error)
}

type linuxMachineSourceErrors []error

func (e linuxMachineSourceErrors) Error() string {
	reasons := make([]string, 0, len(e))
	for _, cause := range e {
		reasons = append(reasons, cause.Error())
	}
	return strings.NewReplacer("\n", " ", "\r", " ").Replace(strings.Join(reasons, "; "))
}

func (e linuxMachineSourceErrors) Unwrap() []error { return e }

func linuxMachineIdentity(ctx context.Context, open func(string, bool, uint32) (linuxMachineIDFile, error), uid uint32) (string, error) {
	sources := [...]struct {
		path     string
		operator bool
	}{
		{path: systemMachineIDPath},
		{path: dbusMachineIDPath},
		{path: operatorHostIDPath, operator: true},
	}
	var failures linuxMachineSourceErrors
	var diagnostic MachineIdentityDiagnostic
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		value, err := readLinuxMachineID(source.path, source.operator, open, uid)
		if canceled := ctx.Err(); canceled != nil {
			return "", canceled
		}
		if err == nil {
			return value, nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", source.path, err))
		entry := linuxMachineFailureSource(err, source.path)
		diagnostic.Sources = append(diagnostic.Sources, entry)
	}
	return "", machineIdentityFailure{cause: failures, diagnostic: diagnostic}
}

func readLinuxMachineID(path string, operator bool, open func(string, bool, uint32) (linuxMachineIDFile, error), uid uint32) (string, error) {
	file, err := open(path, operator, uid)
	if err != nil {
		return "", linuxMachineIOFailure(MachineIdentityOpenErrno, err)
	}
	defer func() { _ = file.Close() }()
	if err := checkLinuxMachineIDMetadata(file, uid, false); err != nil {
		return "", err
	}

	limit := 128
	if operator {
		limit = 33
	}
	raw, err := io.ReadAll(io.LimitReader(file, int64(limit+1)))
	if err != nil {
		return "", linuxMachineIOFailure(MachineIdentityReadErrno, err)
	}
	if len(raw) > limit {
		return "", linuxMachineReasonError{source: MachineIdentitySource{Reason: MachineIdentityTooLong, ByteLimit: uint16(limit)}}
	}

	value := strings.TrimSpace(string(raw))
	if operator {
		value = strings.TrimSuffix(string(raw), "\n")
	}
	switch value {
	case "":
		return "", linuxMachineReason(MachineIdentityEmpty)
	case "uninitialized":
		return "", linuxMachineReason(MachineIdentityUninitialized)
	}
	var decoded [16]byte
	if len(value) != hex.EncodedLen(len(decoded)) || (operator && value != strings.ToLower(value)) {
		return "", linuxMachineReason(MachineIdentityMalformed)
	}
	if _, err := hex.Decode(decoded[:], []byte(value)); err != nil {
		var invalid hex.InvalidByteError
		if !errors.As(err, &invalid) {
			return "", fmt.Errorf("malformed machine identity: %w", err)
		}
		return "", linuxMachineReasonError{
			source: MachineIdentitySource{Reason: MachineIdentityInvalidHex, InvalidByte: byte(invalid)},
			cause:  invalid,
		}
	}
	if decoded == ([16]byte{}) {
		return "", linuxMachineReason(MachineIdentityZero)
	}
	return hex.EncodeToString(decoded[:]), nil
}

func openLinuxMachineIDFile(path string, operator bool, uid uint32) (linuxMachineIDFile, error) {
	const leafFlags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK
	if !operator {
		return openLinuxMachineIDAt(unix.AT_FDCWD, path, leafFlags)
	}

	// Anchor each lookup to a validated directory descriptor so replacing a
	// directory entry cannot redirect the next open.
	parent := filepath.Dir(path)
	etc, err := openLinuxMachineIDDir(unix.AT_FDCWD, filepath.Dir(parent), uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = etc.Close() }()
	weft, err := openLinuxMachineIDDir(int(etc.Fd()), filepath.Base(parent), uid)
	if err != nil {
		return nil, err
	}
	defer func() { _ = weft.Close() }()
	return openLinuxMachineIDAt(int(weft.Fd()), filepath.Base(path), leafFlags|unix.O_NOFOLLOW)
}

func openLinuxMachineIDDir(parent int, path string, uid uint32) (*os.File, error) {
	file, err := openLinuxMachineIDAt(parent, path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_DIRECTORY)
	if err != nil {
		return nil, linuxMachineDirectoryError{directory: path, opening: true, cause: linuxMachineIOFailure(MachineIdentityOpenErrno, err)}
	}
	if err := checkLinuxMachineIDMetadata(file, uid, true); err != nil {
		_ = file.Close()
		return nil, linuxMachineDirectoryError{directory: path, cause: err}
	}
	return file, nil
}

func openLinuxMachineIDAt(parent int, path string, flags int) (*os.File, error) {
	fd, err := unix.Openat(parent, path, flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func checkLinuxMachineIDMetadata(file linuxMachineIDFile, uid uint32, directory bool) error {
	info, err := file.Stat()
	if err != nil {
		return linuxMachineIOFailure(MachineIdentityStatErrno, err)
	}
	if !directory && !info.Mode().IsRegular() {
		return linuxMachineReason(MachineIdentityNotRegular)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return linuxMachineReason(MachineIdentityOwnerUnavailable)
	}
	if stat.Uid != uid {
		return linuxMachineReasonError{source: MachineIdentitySource{Reason: MachineIdentityOwnerMismatch, OwnerUID: stat.Uid, WantedUID: uid}}
	}
	if info.Mode().Perm()&0022 != 0 {
		return linuxMachineReason(MachineIdentityWritable)
	}
	return nil
}

type linuxMachineReasonError struct {
	source MachineIdentitySource
	cause  error
}

func linuxMachineReason(reason MachineIdentityReason) error {
	return linuxMachineReasonError{source: MachineIdentitySource{Reason: reason}}
}

func (e linuxMachineReasonError) Error() string {
	if e.cause != nil && e.source.Reason != MachineIdentityInvalidHex {
		return e.cause.Error()
	}
	return e.source.causeText()
}

func (e linuxMachineReasonError) Unwrap() error { return e.cause }

func linuxMachineIOFailure(reason MachineIdentityReason, err error) error {
	// A failed operator-directory lookup already identifies its stage.
	if _, ok := err.(linuxMachineDirectoryError); ok {
		return err
	}
	return linuxMachineReasonError{source: MachineIdentitySource{Reason: reason}, cause: err}
}

type linuxMachineDirectoryError struct {
	directory string
	opening   bool
	cause     error
}

func (e linuxMachineDirectoryError) Error() string {
	if e.opening {
		return fmt.Sprintf("open directory %s: %v", e.directory, e.cause)
	}
	return fmt.Sprintf("directory %s: %v", e.directory, e.cause)
}

func (e linuxMachineDirectoryError) Unwrap() error { return e.cause }

func linuxMachineFailureSource(err error, path string) MachineIdentitySource {
	fallback := MachineIdentitySource{Path: path, Reason: MachineIdentityOther}
	var directory string
	if dir, ok := err.(linuxMachineDirectoryError); ok {
		directory, err = dir.directory, dir.cause
		if directory != "/etc" && directory != "weft" {
			return fallback
		}
	}
	failure, ok := err.(linuxMachineReasonError)
	if !ok {
		return fallback
	}
	s := failure.source
	s.Path, s.Directory = path, directory
	switch s.Reason {
	case MachineIdentityOpenErrno, MachineIdentityReadErrno, MachineIdentityStatErrno:
		if failure.cause == fs.ErrNotExist || failure.cause == fs.ErrPermission {
			// An open-directory prefix requires an errno to retain its original shape.
			if directory != "" && s.Reason == MachineIdentityOpenErrno {
				return fallback
			}
			s.Reason = MachineIdentityNotExist
			if failure.cause == fs.ErrPermission {
				s.Reason = MachineIdentityPermission
			}
			return s
		}
		return linuxMachineErrnoSource(s, failure.cause, fallback)
	default:
		return s
	}
}

func linuxMachineErrnoSource(s MachineIdentitySource, cause error, fallback MachineIdentitySource) MachineIdentitySource {
	if pathErr, ok := cause.(*fs.PathError); ok {
		if pathErr.Path != s.descriptorPath() ||
			(s.Reason != MachineIdentityReadErrno || pathErr.Op != "read") &&
				(s.Reason != MachineIdentityStatErrno || pathErr.Op != "stat") {
			return fallback
		}
		s.PathError, cause = true, pathErr.Err
	}
	errno, ok := cause.(syscall.Errno)
	if !ok || errno == 0 || errno > 65535 {
		return fallback
	}
	s.Errno = uint16(errno)
	if machineIdentityErrnoText(s.Path, s.Errno) != errno.Error() {
		return fallback
	}
	return s
}
