package reviewbudget

import (
	"errors"
	"math"
	"strings"
	"testing"
)

// TestEffectiveReviewBytesCap_FallsBackOnGarbage confirms that an
// unparseable WEFT_REVIEW_MAX_BYTES value does NOT silently disable the
// guard — it falls back to the compile-time default. This locks the
// "typo in env var ≠ remove the cap" guarantee.
func TestEffectiveReviewBytesCap_FallsBackOnGarbage(t *testing.T) {
	cases := []string{"", "  ", "abc", "-100", "0", "1.5"}
	for _, v := range cases {
		t.Run("value="+v, func(t *testing.T) {
			t.Setenv(ReviewBytesCapEnv, v)
			if got := EffectiveReviewBytesCap(); got != MaxReviewBytesTotal {
				t.Errorf("EffectiveReviewBytesCap with %s=%q = %d, want default %d",
					ReviewBytesCapEnv, v, got, MaxReviewBytesTotal)
			}
		})
	}
}

// TestEffectiveReviewBytesCap_HonorsValidOverride confirms a valid positive
// integer override replaces the default.
func TestEffectiveReviewBytesCap_HonorsValidOverride(t *testing.T) {
	t.Setenv(ReviewBytesCapEnv, "2048")
	if got := EffectiveReviewBytesCap(); got != 2048 {
		t.Errorf("EffectiveReviewBytesCap = %d, want 2048", got)
	}
}

// TestBudget_PreCheckRejectsBeforeAllocation pins the contract that a single
// file whose stat-reported size alone breaches the cap is rejected by
// PreCheck — the call site can then skip os.ReadFile entirely, never
// allocating the file into memory.
func TestBudget_PreCheckRejectsBeforeAllocation(t *testing.T) {
	t.Setenv(ReviewBytesCapEnv, "1024")
	b := New()
	if b.Cap() != 1024 {
		t.Fatalf("Cap() = %d, want 1024", b.Cap())
	}

	err := b.PreCheck("huge.go", 4096)
	if err == nil {
		t.Fatal("PreCheck returned nil for an over-cap file; want OverCapError")
	}
	var oce *OverCapError
	if !errors.As(err, &oce) {
		t.Fatalf("PreCheck error is %T, want *OverCapError", err)
	}
	if oce.Projected != 4096 || oce.Cap != 1024 || oce.Path != "huge.go" {
		t.Errorf("OverCapError = %+v, want Cap=1024 Path=huge.go Projected=4096", oce)
	}
	msg := oce.Error()
	for _, want := range []string{"1024-byte in-memory cap", "4096", ReviewBytesCapEnv, "huge.go"} {
		if !strings.Contains(msg, want) {
			t.Errorf("OverCapError message missing %q in:\n%s", want, msg)
		}
	}
}

// TestBudget_CumulativeRejection confirms the running total accumulates
// across files and rejects once cumulative bytes breach the cap, naming the
// cumulative total (not just the offending file's size).
func TestBudget_CumulativeRejection(t *testing.T) {
	t.Setenv(ReviewBytesCapEnv, "1024")
	b := New()

	// First file: 700 bytes — admitted.
	if err := b.PreCheck("a.go", 700); err != nil {
		t.Fatalf("PreCheck(a.go, 700) under cap returned error: %v", err)
	}
	if err := b.Add("a.go", 700); err != nil {
		t.Fatalf("Add(a.go, 700) under cap returned error: %v", err)
	}

	// Second file: 700 bytes — cumulative 1400 > 1024, must reject.
	err := b.PreCheck("b.go", 700)
	if err == nil {
		t.Fatal("PreCheck(b.go) returned nil for cumulative over-cap; want OverCapError")
	}
	var oce *OverCapError
	if !errors.As(err, &oce) {
		t.Fatalf("error is %T, want *OverCapError", err)
	}
	if oce.Projected != 1400 {
		t.Errorf("cumulative Projected = %d, want 1400", oce.Projected)
	}
}

// TestBudget_AddCatchesTOCTOUGrowth confirms the post-read Add re-check
// rejects a file that PreCheck passed (size 0 / unknown at stat time, e.g. a
// streaming pseudo-file) but whose actual read length breaches the cap.
func TestBudget_AddCatchesPostReadGrowth(t *testing.T) {
	t.Setenv(ReviewBytesCapEnv, "1024")
	b := New()

	// PreCheck with size 0 (unknown / non-regular) is a no-op pass.
	if err := b.PreCheck("stream", 0); err != nil {
		t.Fatalf("PreCheck(stream, 0) returned error: %v", err)
	}
	// But the actual read returned 2048 bytes — Add must reject.
	err := b.Add("stream", 2048)
	if err == nil {
		t.Fatal("Add(stream, 2048) returned nil; want OverCapError on post-read growth")
	}
	var oce *OverCapError
	if !errors.As(err, &oce) {
		t.Fatalf("error is %T, want *OverCapError", err)
	}
}

// TestBudget_OverflowSafe is the adversarial regression: a stat-reported size
// near math.MaxInt64 must NOT wrap the cumulative sum negative and slip past
// the cap. With a prior admitted file, used + MaxInt64 overflows; the
// subtraction-based check must still reject, and Projected must saturate
// rather than report a wrapped-negative number.
func TestBudget_OverflowSafe(t *testing.T) {
	t.Setenv(ReviewBytesCapEnv, "1024")
	b := New()

	// Admit a small file so used > 0; then used + MaxInt64 would overflow.
	if err := b.Add("a.go", 100); err != nil {
		t.Fatalf("Add(a.go, 100) returned error: %v", err)
	}

	err := b.PreCheck("evil.go", math.MaxInt64)
	if err == nil {
		t.Fatal("PreCheck with size=MaxInt64 returned nil; overflow bypassed the cap")
	}
	var oce *OverCapError
	if !errors.As(err, &oce) {
		t.Fatalf("error is %T, want *OverCapError", err)
	}
	if oce.Projected < 0 {
		t.Errorf("Projected wrapped negative (%d); saturating add expected", oce.Projected)
	}
	if oce.Projected != math.MaxInt64 {
		t.Errorf("Projected = %d, want saturated math.MaxInt64", oce.Projected)
	}

	// Same overflow shape through Add (post-read path). Use a runtime int
	// value (not the MaxInt64 constant literal, which would overflow `int`
	// on a 32-bit compile); maxInt is MaxInt on whatever platform this runs.
	maxInt := int(^uint(0) >> 1)
	if err := b.Add("evil.go", maxInt); err == nil {
		t.Fatal("Add with n=MaxInt returned nil; overflow bypassed the cap")
	}
}

// TestBudget_PreCheckIgnoresNonPositiveSize confirms a zero or negative size
// is a no-op (non-regular files have unknown size at stat time).
func TestBudget_PreCheckIgnoresNonPositiveSize(t *testing.T) {
	t.Setenv(ReviewBytesCapEnv, "1024")
	b := New()
	if err := b.PreCheck("x", 0); err != nil {
		t.Errorf("PreCheck(x, 0) = %v, want nil", err)
	}
	if err := b.PreCheck("x", -5); err != nil {
		t.Errorf("PreCheck(x, -5) = %v, want nil", err)
	}
}
