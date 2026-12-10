//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
)

// The baseline holds the whole host process census, so it grows with the host.
// verify reads it under baselineLimit and must decode it under the same limit.
func TestVerifyDecodesBaselineUpToReadLimit(t *testing.T) {
	base := `{"census":[],"records":[]}`
	raw := base + strings.Repeat(" ", (5<<20)-len(base))
	err := run(t.Context(), []string{"verify", t.TempDir()}, strings.NewReader(raw), &bytes.Buffer{})
	var refused *jsonstrict.Error
	if errors.As(err, &refused) && refused.Rule == "size" {
		t.Fatalf("baseline within the read limit was refused at decode: %v", err)
	}
	over := base + strings.Repeat(" ", baselineLimit+1-len(base))
	if err := run(t.Context(), []string{"verify", t.TempDir()}, strings.NewReader(over), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "baseline too large") {
		t.Fatalf("baseline over the read limit was not refused: %v", err)
	}
}
