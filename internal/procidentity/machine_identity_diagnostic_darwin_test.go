//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinTypedMachineIdentityReasons(t *testing.T) {
	for _, tc := range []struct {
		name, path, oldReason string
		machineErr, bootErr   error
		boot                  string
		reason                MachineIdentityReason
		errno                 uint16
	}{
		{name: "machine_unavailable", path: "IOPlatformUUID", oldReason: "native machine identity unavailable",
			machineErr: errors.New("native machine identity unavailable"), reason: MachineIdentityDarwinUnavailable},
		{name: "invalid_machine", path: "IOPlatformUUID", oldReason: "invalid native machine identity",
			machineErr: errors.New("invalid native machine identity"), reason: MachineIdentityDarwinInvalid},
		{name: "invalid_boot", path: "kern.bootsessionuuid", oldReason: "invalid native boot session identity",
			boot: "not-a-uuid", reason: MachineIdentityDarwinInvalidBoot},
		{name: "boot_errno", path: "kern.bootsessionuuid", oldReason: unix.EIO.Error(),
			bootErr: unix.EIO, reason: MachineIdentityDarwinSysctlErrno, errno: uint16(unix.EIO)},
		{name: "boot_other", path: "kern.bootsessionuuid", oldReason: "machine identity source failed",
			bootErr: errors.New("private arbitrary sysctl cause"), reason: MachineIdentityOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sources := darwinProcessHostSources(func(context.Context) (string, error) {
				return "machine", tc.machineErr
			}, func(string) (string, error) { return tc.boot, tc.bootErr })
			_, err := processHostIdentityFromSources(t.Context(), sources)
			want := processHostFailurePrefix + tc.oldReason
			wantLocal := want
			if tc.reason == MachineIdentityOther {
				wantLocal = processHostFailurePrefix + tc.bootErr.Error()
			}
			if err == nil || err.Error() != wantLocal {
				t.Errorf("local diagnostic = %v, want %q", err, wantLocal)
			}
			assertTypedMachineIdentity(t, err, MachineIdentityDiagnostic{Sources: []MachineIdentitySource{
				{Path: tc.path, Reason: tc.reason, Errno: tc.errno},
			}}, want)
		})
	}
}
