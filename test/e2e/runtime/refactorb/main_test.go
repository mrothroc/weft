package refactorb

import (
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// The Refactor B tests share a package in the serialized e2e suite.
func TestMain(m *testing.M) { e2eutil.RunTests(m) }
