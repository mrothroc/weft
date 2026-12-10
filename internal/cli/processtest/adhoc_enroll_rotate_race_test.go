//go:build unix

package processtest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func enrollmentWaitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		select {
		case <-deadline:
			t.Fatal("fixture durability boundary not reached")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestAdhocEnrollRotateRaces(t *testing.T) {
	cliartifact.ParallelProcess(t)
	f := newEnrollmentFixtureExplicit(t)
	initial := f.enrollFault(t, enrollmenttest.OrdinaryFault{})
	phase := filepath.Join(t.TempDir(), "rotation")
	binary := buildEnrollmentOverlay(t)
	t.Run("acquired_marker", func(t *testing.T) {
		control := newEnrollmentFixtureExplicit(t)
		control.seed(t)
		control.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
		marker := filepath.Join(t.TempDir(), "native")
		control.enrollFault(t, enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.RotationTrace, Path: marker}, "--rotate")
		if raw, err := os.ReadFile(marker + ".acquired"); err != nil || string(raw) != "acquired" {
			t.Fatalf("rotation did not record native acquisition: %q %v", raw, err)
		}
	})
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	args := []string{"adhoc", "enroll", "--root", f.root, "--rotate", "--json"}
	first := f.faultChild(t, enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.RotationHold, Path: phase}, "enroll-cli", args...)
	second := f.faultChild(t, enrollmenttest.OrdinaryFault{Scenario: enrollmenttest.RotationTrace, Path: phase}, "enroll-cli", args...)
	var firstOut, firstDiag, secondOut, secondDiag bytes.Buffer
	first.Stdout = &firstOut
	first.Stderr = &firstDiag
	second.Stdout = &secondOut
	second.Stderr = &secondDiag
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Process.Kill(); _ = first.Wait() })
	enrollmentWaitFile(t, phase+".ready")
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Process.Kill(); _ = second.Wait() })
	deadline := time.After(10 * time.Second)
waiting:
	for {
		if _, err := os.Stat(phase + ".acquired"); err == nil {
			t.Fatal("second rotation entered authority lock before first request finished")
		}
		if _, err := os.Stat(phase + ".waiting"); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("second rotation did not reach lock contention")
		case <-time.After(5 * time.Millisecond):
			continue waiting
		}
	}
	if err := os.WriteFile(phase+".release", []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(); err != nil {
		t.Fatalf("first rotation: %v %s", err, firstDiag.String())
	}
	secondErr := second.Wait()
	var one, two enrollmentResult
	if err := json.Unmarshal(firstOut.Bytes(), &one); err != nil {
		t.Fatal(err)
	}
	if secondErr != nil {
		if secondOut.Len() != 0 || !json.Valid(secondDiag.Bytes()) || (!bytes.Contains(secondDiag.Bytes(), []byte("adhoc_enrollment_recovery_required")) && !bytes.Contains(secondDiag.Bytes(), []byte("adhoc_enrollment_unavailable"))) {
			t.Fatalf("unexpected competing rotation failure: %v %s", secondErr, secondDiag.String())
		}
		// Observe current trust before deciding whether another rotation is needed.
		two = f.enrollFault(t, enrollmenttest.OrdinaryFault{})
		if two.IssuerEpoch == one.IssuerEpoch {
			two = f.enrollFault(t, enrollmenttest.OrdinaryFault{}, "--rotate")
		}
	} else if err := json.Unmarshal(secondOut.Bytes(), &two); err != nil {
		t.Fatal(err)
	}
	if initial.IssuerID != one.IssuerID || one.IssuerID != two.IssuerID || initial.IssuerEpoch == one.IssuerEpoch || one.IssuerEpoch == two.IssuerEpoch {
		t.Fatal("complete rotation requests did not serialize distinct epochs")
	}
	if f.enrollFault(t, enrollmenttest.OrdinaryFault{}) != two {
		t.Fatal("rotation race returned a mixed snapshot")
	}
	cfg := enrollmentConfigExplicit(t, f.inputs, f.root)
	keys, err := filepath.Glob(filepath.Join(cfg.IssuerDirectory, "*.key"))
	if err != nil || len(keys) != 3 {
		t.Fatal("rotation race lost history or minted an extra epoch")
	}
}
