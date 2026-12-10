package cli

import (
	"testing"

	"wefthq.dev/weft/internal/cli/plugincheck"
	"wefthq.dev/weft/internal/install"
)

// TestDeclaredExitTokensDisjoint is the total instrument over declared sets.
// It does not claim the AH capstone observes assets ERROR or plugin MATCH/DIVERGED.
//
// The plugin set is assembled from two packages on purpose. Do not collapse it.
// internal/install owns asset state and must not import internal/cli (no process-exit
// dependency). internal/cli already imports plugincheck, so plugincheck cannot import
// cli without a cycle. MATCH/DIVERGED/UNVERIFIABLE therefore live in plugincheck;
// PLUGIN_ABSENT and NOT_APPLICABLE live in cli, the only emitter. Dropping either
// half makes this test blind to that half.
func TestDeclaredExitTokensDisjoint(t *testing.T) {
	pluginSet := map[string]string{
		plugincheck.OutcomeMatch:        "internal/cli/plugincheck",
		plugincheck.OutcomeDiverged:     "internal/cli/plugincheck",
		plugincheck.OutcomeUnverifiable: "internal/cli/plugincheck",
		PluginOutcomeAbsent:             "internal/cli",
		PluginOutcomeNotApplicable:      "internal/cli",
	}
	for _, token := range install.AssetStates() {
		if pkg, ok := pluginSet[token]; ok {
			t.Errorf("declared token collision: surfaces internal/install and %s both declare %s", pkg, token)
		}
	}
}
