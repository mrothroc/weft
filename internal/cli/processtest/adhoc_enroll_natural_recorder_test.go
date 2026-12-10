//go:build unix

package processtest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func TestAdhocEnrollmentNaturalRecorderOverlay(t *testing.T) {
	if os.Getenv("GO_WEFT_ENROLL_NATURAL_RECORDER") != "1" {
		t.Skip("opt-in recorder compilation")
	}
	f := newEnrollmentFixtureExplicit(t)
	cfg := f.seed(t)
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", buildEnrollmentOverlay(t))
	events := filepath.Join(t.TempDir(), "natural.jsonl")
	f.enrollFault(t, enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.NaturalRecord, Path: events, RecorderRole: "recorder", RecorderSource: cfg.Path})
	raw, err := os.ReadFile(events)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"Event":"process"`)) || !bytes.Contains(raw, []byte(`"Result":"exit=0"`)) {
		t.Fatal("missing natural recorder lifecycle")
	}
	t.Run("explicit_exit", func(t *testing.T) {
		events := filepath.Join(t.TempDir(), "rejected.jsonl")
		fault := enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.NaturalRecord, Path: events, RecorderRole: "recorder", RecorderSource: cfg.Path}
		cmd := f.faultChild(t, fault, "enroll-cli", "--invalid-enrollment-proof-option")
		out, err := cmd.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() <= 0 {
			t.Fatalf("recorder command did not explicitly exit: %v %s", err, out)
		}
		raw, err := os.ReadFile(events)
		if err != nil || !bytes.Contains(raw, []byte(`"Event":"process"`)) ||
			!bytes.Contains(raw, []byte(fmt.Sprintf(`"Result":"exit=%d"`, exit.ExitCode()))) {
			t.Fatalf("missing natural recorder explicit-exit lifecycle: %v %s", err, raw)
		}
	})
}
