package capstones

import (
	"fmt"
	"testing"
)

type ahObservation struct {
	surface       string
	exit          int
	discriminator string
}

// observe records a discriminator parsed from command output. Callers must pass the
// emitted token, never an expected parameter or a string literal. An expectation-fed
// ledger makes ahObservedTokenDisjoint a statement about the test table, not the binary.
// The pattern is ah_capstone_docs_test.go, which parses then observes the parsed value.
// mcp_refusal in ah_capstone_freshness_test.go is a known remaining literal and is not
// part of either collision surface.
func (h ahHost) observe(surface string, exit int, discriminator string) {
	h.observations[surface+"/"+discriminator] = ahObservation{surface, exit, discriminator}
}

func ahCollisionMatrix(t *testing.T, h ahHost) {
	t.Helper()
	// Numbers overlap intentionally; a discriminator without its surface is ambiguous.
	for _, want := range []ahObservation{
		{"assets", 0, "IN_SYNC"}, {"assets", 1, "CHANGES_REQUIRED"},
		{"assets", 3, "INDEX_ABSENT"}, {"assets", 3, "EMPTY_INDEX"},
		{"plugin", 2, "UNVERIFIABLE"}, {"plugin", 3, "PLUGIN_ABSENT"}, {"plugin", 3, "NOT_APPLICABLE"},
		{"mcp_refusal", -1, "unverifiable"}, {"docs_inventory", -1, "SNAPSHOT"},
	} {
		got, ok := h.observations[want.surface+"/"+want.discriminator]
		if !ok || got != want {
			t.Errorf("AC8 typed observation missing: want=%+v got=%+v", want, got)
		}
		t.Logf("AC8 %s", fmt.Sprint(got))
	}
	t.Log("AC8 plugin MATCH/0 and DIVERGED/1 are HONEST SENTINEL seam coverage: TestPluginCheckEnvelopes and TestCompareDirections; docs INDETERMINATE is the app refresh seam. Neither is claimed E2E by this run.")
	ahObservedTokenDisjoint(t, h)
}

// ahObservedTokenDisjoint fails when the same discriminator is observed on both
// the assets and plugin surfaces. It pins a set intersection, never a count.
// It does not observe assets ERROR, plugin MATCH, or plugin DIVERGED. Those stay
// on the declared-set unit test. Invalid asset invocation prints no result token
// and is not observed. INVALID_INVOCATION is emitted by weft gate run
// (internal/cli/gate.go), exit 8, and is not an assets token.
func ahObservedTokenDisjoint(t *testing.T, h ahHost) {
	t.Helper()
	assets := map[string]bool{}
	plugin := map[string]bool{}
	for _, obs := range h.observations {
		switch obs.surface {
		case "assets":
			assets[obs.discriminator] = true
		case "plugin":
			plugin[obs.discriminator] = true
		}
	}
	for token := range assets {
		if plugin[token] {
			t.Errorf("AC8 token collision: surfaces assets and plugin both emitted %s", token)
		}
	}
}
