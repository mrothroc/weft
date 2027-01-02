package executor

import "testing"

// TestEngineExitReasonsCarryTheirDiagnostic pins the typed engine-exit reasons
// whose stderr tail survives to the operator (engine_failure line, run inspect
// and the run state record). An unauthenticated engine is one of them: its tail
// names the provider that refused.
func TestEngineExitReasonsCarryTheirDiagnostic(t *testing.T) {
	for _, reason := range []string{"ENGINE_CRASH", "STAGE_ENGINE_CRASH_REPEATED", "ENGINE_RATE_LIMITED", "ENGINE_UNAUTHENTICATED"} {
		if !IsEngineExitReason(reason) {
			t.Errorf("IsEngineExitReason(%q) = false, want true", reason)
		}
		got := EngineExitDiagnosticFromReason(reason + ": stderr_tail: No API key found for openrouter.")
		if got == nil || got.Reason != reason || got.Message != "No API key found for openrouter." {
			t.Errorf("diagnostic for %s = %+v", reason, got)
		}
	}
	if IsEngineExitReason("GATE_ERROR") {
		t.Error("IsEngineExitReason accepted a non-engine reason")
	}
}
