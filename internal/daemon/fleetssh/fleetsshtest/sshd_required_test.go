//go:build darwin || linux

package fleetsshtest

import "testing"

// TestSSHDUnavailablePolicy pins that the real-sshd fixture is required by
// default: an unavailable fixture fails the run unless WEFT_FLEET_SSHD_SKIP
// carries a non-empty reason, and a skip prints that reason.
func TestSSHDUnavailablePolicy(t *testing.T) {
	const detail = "sshd is unavailable on PATH and at /usr/sbin/sshd"
	for _, tc := range []struct {
		name, reason, message string
		skip                  bool
	}{
		{name: "unset_fails", message: "real-sshd fixture unavailable: " + detail + " (set WEFT_FLEET_SSHD_SKIP=<reason> to skip on a host that cannot run sshd)"},
		{name: "blank_reason_fails", reason: "  ", message: "real-sshd fixture unavailable: " + detail + " (set WEFT_FLEET_SSHD_SKIP=<reason> to skip on a host that cannot run sshd)"},
		{name: "reason_skips", reason: "container runs as root", skip: true, message: `skipped by WEFT_FLEET_SSHD_SKIP="container runs as root": real-sshd fixture unavailable: ` + detail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			skip, message := UnavailableOutcome(tc.reason, detail)
			if skip != tc.skip || message != tc.message {
				t.Fatalf("got skip=%t %q; want skip=%t %q", skip, message, tc.skip, tc.message)
			}
		})
	}
}
