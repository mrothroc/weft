package agentcorrectness

import (
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// This isolated capstone uses the same build/watchdog TestMain as the
// refactor capstones. Recursive e2e discovery selects it for the gate.
func TestMain(m *testing.M) { e2eutil.RunTests(m) }
