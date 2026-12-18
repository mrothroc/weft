package verificationbudget

import (
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestSupportedPlansFitDeclaredMaximum(t *testing.T) {
	for _, tc := range []struct {
		commands   int
		test, want time.Duration
	}{
		{0, 15 * time.Minute, 65 * time.Minute},
		{0, 0, 75 * time.Minute},
		{0, 20 * time.Minute, 75 * time.Minute},
		{1, 0, 20 * time.Minute},
		{12, 0, 75 * time.Minute},
	} {
		if got := Duration(tc.commands, tc.test); got != tc.want || got > Maximum {
			t.Errorf("commands=%d test=%s: got %s, want %s", tc.commands, tc.test, got, tc.want)
		}
	}
	if Maximum > transport.MaxGateEvaluation || MaxCommands != 12 || Duration(MaxCommands+1, 0) <= Maximum || Duration(0, MaxTest+1) <= Maximum {
		t.Fatal("policy boundaries disagree with the host")
	}
}
