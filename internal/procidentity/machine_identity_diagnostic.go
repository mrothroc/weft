package procidentity

import (
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"
)

const (
	systemMachineIDPath          = "/etc/machine-id"
	dbusMachineIDPath            = "/var/lib/dbus/machine-id"
	operatorHostIDPath           = "/etc/weft/host-id"
	darwinMachineIDSource        = "IOPlatformUUID"
	darwinBootIDSource           = "kern.bootsessionuuid"
	nativeProcessHostSource      = "native_process_host"
	processHostSourceUnavailable = "native process host source unavailable"
)

// MachineIdentityReason is the closed reason vocabulary for a native source.
type MachineIdentityReason string

const (
	MachineIdentityNotExist          MachineIdentityReason = "not_exist"
	MachineIdentityPermission        MachineIdentityReason = "permission"
	MachineIdentityOpenErrno         MachineIdentityReason = "open_errno"
	MachineIdentityReadErrno         MachineIdentityReason = "read_errno"
	MachineIdentityStatErrno         MachineIdentityReason = "stat_errno"
	MachineIdentityEmpty             MachineIdentityReason = "empty"
	MachineIdentityUninitialized     MachineIdentityReason = "uninitialized"
	MachineIdentityMalformed         MachineIdentityReason = "malformed"
	MachineIdentityInvalidHex        MachineIdentityReason = "invalid_hex"
	MachineIdentityZero              MachineIdentityReason = "zero"
	MachineIdentityTooLong           MachineIdentityReason = "too_long"
	MachineIdentityNotRegular        MachineIdentityReason = "not_regular"
	MachineIdentityOwnerUnavailable  MachineIdentityReason = "owner_unavailable"
	MachineIdentityOwnerMismatch     MachineIdentityReason = "owner_mismatch"
	MachineIdentityWritable          MachineIdentityReason = "writable"
	MachineIdentityDarwinUnavailable MachineIdentityReason = "darwin_unavailable"
	MachineIdentityDarwinInvalid     MachineIdentityReason = "darwin_invalid"
	MachineIdentityDarwinInvalidBoot MachineIdentityReason = "darwin_invalid_boot"
	MachineIdentityDarwinSysctlErrno MachineIdentityReason = "darwin_sysctl_errno"
	MachineIdentityOther             MachineIdentityReason = "other"
)

type MachineIdentitySource struct {
	Path        string                `json:"path"`
	Reason      MachineIdentityReason `json:"reason"`
	ByteLimit   uint16                `json:"byte_limit,omitempty"`
	OwnerUID    uint32                `json:"owner_uid,omitempty"`
	WantedUID   uint32                `json:"wanted_uid,omitempty"`
	Errno       uint16                `json:"errno,omitempty"`
	InvalidByte byte                  `json:"invalid_byte,omitempty"`
	PathError   bool                  `json:"path_error,omitempty"`
	Directory   string                `json:"directory,omitempty"`
}

type MachineIdentityDiagnostic struct {
	Sources []MachineIdentitySource `json:"sources"`
}

// UnavailableMachineIdentityDiagnostic projects failures with no known source.
func UnavailableMachineIdentityDiagnostic() MachineIdentityDiagnostic {
	return MachineIdentityDiagnostic{Sources: []MachineIdentitySource{
		{Path: nativeProcessHostSource, Reason: MachineIdentityOther},
	}}
}

func (d MachineIdentityDiagnostic) Error() string { return d.Format() }

func (d MachineIdentityDiagnostic) Format() string {
	reasons := make([]string, 0, len(d.Sources))
	for _, source := range d.Sources {
		reason := source.reasonText()
		if source.Path != darwinMachineIDSource && source.Path != darwinBootIDSource && source.Path != nativeProcessHostSource {
			reason = source.Path + ": " + reason
		}
		reasons = append(reasons, reason)
	}
	return processHostSourceUnavailable + ": " + strings.Join(reasons, "; ")
}

// Validate the closed source list and operands before rendering a wire value.
func (d MachineIdentityDiagnostic) Valid() bool {
	switch len(d.Sources) {
	case 1:
		s := d.Sources[0]
		switch s.Path {
		case nativeProcessHostSource:
			return s == (MachineIdentitySource{Path: nativeProcessHostSource, Reason: MachineIdentityOther})
		case darwinMachineIDSource:
			switch s.Reason {
			case MachineIdentityDarwinUnavailable, MachineIdentityDarwinInvalid, MachineIdentityOther:
				return s == (MachineIdentitySource{Path: s.Path, Reason: s.Reason})
			}
		case darwinBootIDSource:
			switch s.Reason {
			case MachineIdentityDarwinInvalidBoot, MachineIdentityDarwinSysctlErrno, MachineIdentityOther:
				// Directory is an operand of the Linux operator chain only.
				return s.Directory == "" && s.validOperands()
			}
		}
	case 3:
		for i, path := range [...]string{systemMachineIDPath, dbusMachineIDPath, operatorHostIDPath} {
			s := d.Sources[i]
			if s.Path != path || !s.validLinuxReason() || !s.validOperands() {
				return false
			}
		}
		return true
	}
	return false
}

func (s MachineIdentitySource) validLinuxReason() bool {
	switch s.Reason {
	case MachineIdentityOpenErrno, MachineIdentityStatErrno, MachineIdentityNotExist, MachineIdentityPermission,
		MachineIdentityOwnerUnavailable, MachineIdentityOwnerMismatch, MachineIdentityWritable, MachineIdentityOther:
		return s.Directory == "" || s.Path == operatorHostIDPath && (s.Directory == "/etc" || s.Directory == "weft")
	case MachineIdentityReadErrno, MachineIdentityEmpty, MachineIdentityUninitialized, MachineIdentityMalformed,
		MachineIdentityInvalidHex, MachineIdentityZero, MachineIdentityTooLong, MachineIdentityNotRegular:
		return s.Directory == ""
	default:
		return false
	}
}

func (s MachineIdentitySource) validOperands() bool {
	want := MachineIdentitySource{Path: s.Path, Reason: s.Reason, Directory: s.Directory}
	switch s.Reason {
	case MachineIdentityOpenErrno, MachineIdentityReadErrno, MachineIdentityStatErrno, MachineIdentityDarwinSysctlErrno:
		if machineIdentityErrnoText(s.Path, s.Errno) == "" {
			return false
		}
		want.Errno = s.Errno
		want.PathError = s.PathError && (s.Reason == MachineIdentityReadErrno || s.Reason == MachineIdentityStatErrno)
	case MachineIdentityTooLong:
		want.ByteLimit = 128
		if s.Path == operatorHostIDPath {
			want.ByteLimit = 33
		}
	case MachineIdentityOwnerMismatch:
		if s.OwnerUID == s.WantedUID {
			return false
		}
		want.OwnerUID, want.WantedUID = s.OwnerUID, s.WantedUID
	case MachineIdentityInvalidHex:
		if strings.ContainsRune("0123456789abcdefABCDEF", rune(s.InvalidByte)) {
			return false
		}
		want.InvalidByte = s.InvalidByte
	}
	return s == want
}

func (s MachineIdentitySource) reasonText() string {
	text := s.causeText()
	if s.PathError {
		op := "stat"
		if s.Reason == MachineIdentityReadErrno {
			op = "read"
		}
		text = op + " " + s.descriptorPath() + ": " + text
	}
	if s.Directory != "" {
		prefix := "directory "
		if s.Reason == MachineIdentityOpenErrno {
			prefix = "open directory "
		}
		text = prefix + s.Directory + ": " + text
	}
	return text
}

func (s MachineIdentitySource) descriptorPath() string {
	if s.Directory != "" {
		return s.Directory
	}
	if s.Path == operatorHostIDPath {
		return "host-id"
	}
	return s.Path
}

func (s MachineIdentitySource) causeText() string {
	switch s.Reason {
	case MachineIdentityNotExist:
		return fs.ErrNotExist.Error()
	case MachineIdentityPermission:
		return fs.ErrPermission.Error()
	case MachineIdentityOpenErrno, MachineIdentityReadErrno, MachineIdentityStatErrno, MachineIdentityDarwinSysctlErrno:
		return machineIdentityErrnoText(s.Path, s.Errno)
	case MachineIdentityEmpty:
		return "empty machine identity"
	case MachineIdentityUninitialized:
		return "uninitialized machine identity"
	case MachineIdentityMalformed:
		return "malformed machine identity"
	case MachineIdentityInvalidHex:
		return "malformed machine identity: " + hex.InvalidByteError(s.InvalidByte).Error()
	case MachineIdentityZero:
		return "all-zero machine identity"
	case MachineIdentityTooLong:
		return fmt.Sprintf("content exceeds %d bytes", s.ByteLimit)
	case MachineIdentityNotRegular:
		return "not a regular file"
	case MachineIdentityOwnerUnavailable:
		return "owner UID unavailable"
	case MachineIdentityOwnerMismatch:
		return fmt.Sprintf("owner UID %d, want %d", s.OwnerUID, s.WantedUID)
	case MachineIdentityWritable:
		return "group or other write permissions set"
	case MachineIdentityDarwinUnavailable:
		return "native machine identity unavailable"
	case MachineIdentityDarwinInvalid:
		return "invalid native machine identity"
	case MachineIdentityDarwinInvalidBoot:
		return "invalid native boot session identity"
	default:
		return "machine identity source failed"
	}
}

// Keep the original error chain local. Only the projection is available via As.
type machineIdentityFailure struct {
	cause      error
	diagnostic MachineIdentityDiagnostic
}

func (e machineIdentityFailure) Error() string { return e.cause.Error() }
func (e machineIdentityFailure) Unwrap() error { return e.cause }

func (e machineIdentityFailure) As(target any) bool {
	switch out := target.(type) {
	case *MachineIdentityDiagnostic:
		*out = e.diagnostic
		return true
	case **MachineIdentityDiagnostic:
		diagnostic := e.diagnostic
		*out = &diagnostic
		return true
	}
	return false
}
