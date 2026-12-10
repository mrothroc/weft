package singleshot

import (
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestMain owns one host build and the watchdog for this package. The template
// repository is created lazily in the OS temp tree (see templateRepo) and shared
// by every scenario. Its lifetime spans this process; OS temp cleanup reclaims it.
func TestMain(m *testing.M) { e2eutil.RunTests(m) }
