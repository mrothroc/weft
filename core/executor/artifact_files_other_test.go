//go:build !linux && !darwin

package executor

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/process"
)

// TestADR0024UnsupportedPlatformRefuses runs only where the stub compiles. No
// such host runs this suite today, so the Windows vet gate compile-checks it
// and adr0024_platform_guard_test.go carries the proof that runs everywhere.
func TestADR0024UnsupportedPlatformRefuses(t *testing.T) {
	if ArtifactPlatformSupported {
		t.Fatal("the stub build reports artifact collection as supported")
	}
	want := func(step string, err error) {
		t.Helper()
		var failure *ArtifactError
		if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_PLATFORM_UNSUPPORTED" {
			t.Fatalf("%s: want ARTIFACT_PLATFORM_UNSUPPORTED, got %T %v", step, err, err)
		}
	}
	files, err := PrepareArtifactFiles(t.TempDir(), []process.OutputArtifact{{Name: "opaque", Path: ".weft/artifacts/report.md"}})
	want("prepare", err)
	if files != nil {
		t.Fatal("prepare returned a collector on an unsupported platform")
	}
	collected, err := (&ArtifactFiles{}).Collect()
	want("collect", err)
	if collected != nil {
		t.Fatalf("collect returned files on an unsupported platform: %+v", collected)
	}
	if observations, hold := (&ArtifactFiles{}).RecoveryObservations(false); observations != nil || hold {
		t.Fatalf("recovery observations on an unsupported platform: %+v hold=%t", observations, hold)
	}
}
