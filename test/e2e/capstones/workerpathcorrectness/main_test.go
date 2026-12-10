//go:build unix

package workerpathcorrectness

import (
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMain(m *testing.M) { e2eutil.RunTests(m) }
