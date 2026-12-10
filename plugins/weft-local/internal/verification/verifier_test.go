package verification

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVerifier_RealCheck(t *testing.T) {
	dir := t.TempDir()
	// Create a file for the structural check.
	if err := os.WriteFile(filepath.Join(dir, "test.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(5 * time.Second)
	v := NewVerifier(runner, dir)

	ac := "**Structural:**\n- File exists: test.txt\n\n**Behavioral:**\n- echo hello passes"
	result, err := v.Verify(context.Background(), ac, "")
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	if result.FailCount != 0 {
		t.Errorf("fail_count = %d, want 0", result.FailCount)
	}
}

func TestVerifier_EmptyAC(t *testing.T) {
	runner := NewRunner(5 * time.Second)
	v := NewVerifier(runner, ".")

	result, err := v.Verify(context.Background(), "", ".")
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if result != nil {
		t.Error("expected nil result for empty AC")
	}
}

// TestVerifier_ThreeStatesAtCallBoundary pins the three states where the caller
// sees them. State 3 (non-empty input nothing parses) must surface as an error
// at the boundary, not as a zero-work success.
func TestVerifier_ThreeStatesAtCallBoundary(t *testing.T) {
	runner := NewRunner(5 * time.Second)
	v := NewVerifier(runner, ".")

	t.Run("state3 numbered prose is an error", func(t *testing.T) {
		_, err := v.Verify(context.Background(), "1. The gate refuses X.\n2. make check green.", ".")
		if err == nil {
			t.Fatal("err = nil, want ErrNoCriteriaParsed")
		}
		if !errors.Is(err, ErrNoCriteriaParsed) {
			t.Fatalf("errors.Is(err, ErrNoCriteriaParsed) = false; err = %v", err)
		}
	})

	t.Run("state1 empty returns nil nil", func(t *testing.T) {
		result, err := v.Verify(context.Background(), "", ".")
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		if result != nil {
			t.Fatalf("result = %+v, want nil", result)
		}
	})

	t.Run("state1 whitespace is not an error", func(t *testing.T) {
		// Whitespace-only is non-empty to the `ac == ""` guard but trims to
		// empty inside the parser, so it is state 1: no criteria, and no work
		// to do. It must not be reported as an unparsed-input error, and it
		// must not reach the runner as if checks had run.
		result, err := v.Verify(context.Background(), "   \n\t ", ".")
		if err != nil {
			t.Fatalf("err = %v, want nil (state 1)", err)
		}
		if result == nil {
			t.Fatal("result = nil, want a non-nil zero-check result")
		}
		if result.TotalCount != 0 {
			t.Errorf("TotalCount = %d, want 0 (no work performed)", result.TotalCount)
		}
	})
}
