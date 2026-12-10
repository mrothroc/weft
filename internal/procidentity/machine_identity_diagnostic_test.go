package procidentity

import (
	"errors"
	"fmt"
	"testing"
)

// Directory is a typed operand only for the operator host-id chain; any other
// source carrying it would forward free text from the wire into the rendering.
func TestMachineIdentityDiagnosticRejectsForeignDirectory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry MachineIdentitySource
		valid bool
	}{
		{"darwin boot sysctl errno", MachineIdentitySource{Path: darwinBootIDSource, Reason: MachineIdentityDarwinSysctlErrno, Errno: 2, Directory: "/attacker text"}, false},
		{"darwin invalid boot", MachineIdentitySource{Path: darwinBootIDSource, Reason: MachineIdentityDarwinInvalidBoot, Directory: "weft"}, false},
		{"darwin boot other", MachineIdentitySource{Path: darwinBootIDSource, Reason: MachineIdentityOther, Directory: "/etc"}, false},
		{"darwin boot sysctl errno control", MachineIdentitySource{Path: darwinBootIDSource, Reason: MachineIdentityDarwinSysctlErrno, Errno: 2}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := MachineIdentityDiagnostic{Sources: []MachineIdentitySource{tc.entry}}
			if got := d.Valid(); got != tc.valid {
				t.Fatalf("Valid() = %v, want %v for %+v", got, tc.valid, tc.entry)
			}
		})
	}
}

// The diagnostic is itself an error type, so errors.As with a value target must
// recover it as well as the pointer form.
func TestMachineIdentityFailureAsValueAndPointer(t *testing.T) {
	want := MachineIdentityDiagnostic{Sources: []MachineIdentitySource{{Path: nativeProcessHostSource, Reason: MachineIdentityOther}}}
	err := fmt.Errorf("wrapped: %w", machineIdentityFailure{cause: errors.New("local text"), diagnostic: want})
	var value MachineIdentityDiagnostic
	if !errors.As(err, &value) || value.Format() != want.Format() {
		t.Fatalf("errors.As value target = %+v", value)
	}
	var pointer *MachineIdentityDiagnostic
	if !errors.As(err, &pointer) || pointer == nil || pointer.Format() != want.Format() {
		t.Fatalf("errors.As pointer target = %+v", pointer)
	}
}
