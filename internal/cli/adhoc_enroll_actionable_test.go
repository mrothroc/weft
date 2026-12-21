//go:build darwin || linux

package cli

import (
	"strings"
	"testing"
)

type unsafeEnrollmentState struct{}

func (unsafeEnrollmentState) Error() string           { return "private-fixture-state" }
func (unsafeEnrollmentState) ErrorKind() string       { return "adhoc_enrollment_recovery_required" }
func (unsafeEnrollmentState) EnrollmentState() string { return "private-fixture-state" }

func TestAdhocEnrollRecoveryMessagePrivacy(t *testing.T) {
	message := safeEnrollmentError(unsafeEnrollmentState{}).Message
	if strings.Contains(message, "private-fixture-state") {
		t.Fatal("unvalidated state escaped sanitization")
	}
	if !strings.Contains(message, "inconsistent witness") || !strings.Contains(message, "weft tasks dispatch --placement adhoc") {
		t.Fatal("safe fallback lost actionable recovery")
	}
}

func TestAdhocEnrollRecoveryCommandQuoting(t *testing.T) {
	message := safeEnrollmentErrorAtRoot(unsafeEnrollmentState{}, "/source/a'b $value").Message
	if !strings.Contains(message, `--root '/source/a'\''b $value' --executor`) {
		t.Fatal("source root is not safely quoted in the recovery command")
	}
}
