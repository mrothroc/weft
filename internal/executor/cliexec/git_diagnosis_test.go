package cliexec

import (
	"context"
	"errors"
	"testing"
)

// Compatibility diagnosis remains useful independently of the new entry gate:
// the reset capability threshold and backport guidance are not minimum checks.
func TestDiagnoseLaunchGitPreservesBoundaries(t *testing.T) {
	for _, tc := range []struct{ version, detected, boundary string }{
		{"git version 2.36.0\n", "2.36.0", "2.46.0"},
		{"git version 2.45.9\n", "2.45.9", "2.46.0"},
		{"git version 2.39.5 (Apple Git-154)\n", "2.39.5", "2.46.0"},
		{"git version 2.46.0\n", "", ""},
		{"unknown\n", "", ""},
	} {
		t.Run(tc.version, func(t *testing.T) {
			original := errors.New("verification failed")
			run := func(_ []string, args ...string) (string, error) {
				if len(args) != 1 || args[0] != "--version" {
					t.Fatal(args)
				}
				return tc.version, nil
			}
			err := diagnoseLaunchGit(run, nil, original)
			var e *LaunchGitCompatibilityError
			if tc.detected == "" {
				if err != original {
					t.Fatal(err)
				}
				return
			}
			if !errors.As(err, &e) || e.DetectedVersion != tc.detected || e.UpstreamFeatureVersion != tc.boundary || e.RequiredCapability != "empty_value_push_url_reset" || !errors.Is(err, errLaunchGit) {
				t.Fatalf("%#v %v", e, err)
			}
		})
	}
}
func TestDiagnoseLaunchGitCancellationUnchanged(t *testing.T) {
	run := func(_ []string, _ ...string) (string, error) {
		t.Fatal("diagnosis ran after cancellation")
		return "", nil
	}
	if err := diagnoseLaunchGit(run, nil, context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDiagnoseLaunchGitDeadlinePreservesRefusal(t *testing.T) {
	original := errors.New("live push URL mismatch")
	run := func(_ []string, _ ...string) (string, error) {
		return "", context.DeadlineExceeded
	}
	if err := diagnoseLaunchGit(run, nil, original); err != original {
		t.Fatalf("late diagnosis replaced live push URL mismatch: %v", err)
	}
}
