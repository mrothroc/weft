package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func snapshotJSON(t *testing.T, values map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(coreplugin.NewConfigSnapshot(values, nil))
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	return string(raw)
}

// TestResolveClaimAuthorshipEnforcementFrom pins the ADR 0001 cutover reader.
//
// The absent case is the load-bearing one: the host deliberately OMITS a plugin
// config key nobody set, so "absent" is the ordinary state of every operator who
// has not opted in, and it must read as observe rather than as enforcement.
func TestResolveClaimAuthorshipEnforcementFrom(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "env var absent", raw: "", want: false},
		{name: "key unset in a valid snapshot", raw: snapshotJSON(t, map[string]string{"export.enabled": "true"}), want: false},
		{name: "key set true", raw: snapshotJSON(t, map[string]string{ClaimAuthorshipEnforcementKey: "true"}), want: true},
		{name: "key set false", raw: snapshotJSON(t, map[string]string{ClaimAuthorshipEnforcementKey: "false"}), want: false},
		{name: "unparseable snapshot fails to observe, not to enforce", raw: "{not json", want: false},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			var warn bytes.Buffer
			if got := resolveClaimAuthorshipEnforcementFrom(tt.raw, &warn); got != tt.want {
				t.Errorf("resolveClaimAuthorshipEnforcementFrom(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

// TestClaimAuthorshipEnforcementKeyIsDeclaredInTheManifest is the guard against
// the failure mode that would be worst here: a key the operator can SET but that
// reaches no reader.
//
// A typo in either place produces a switch that is accepted by `weft config set`,
// merged across tiers, and forwarded to nowhere — so the operator believes
// enforcement is on while every claim is still admitted. That is strictly worse
// than no switch at all, because it manufactures a false assurance. Asserting the
// manifest and the reader agree, byte for byte, turns that into a test failure.
func TestClaimAuthorshipEnforcementKeyIsDeclaredInTheManifest(t *testing.T) {
	raw, err := os.ReadFile("../../plugins/weft-local/plugin.yaml")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	manifest := string(raw)
	if !strings.Contains(manifest, "config_keys:") {
		t.Fatal("manifest declares no config_keys block; the cutover key would never be forwarded")
	}
	if !strings.Contains(manifest, "name: "+ClaimAuthorshipEnforcementKey) {
		t.Fatalf("manifest does not declare config key %q; `weft config set` would reject it and enforcement would be unreachable",
			ClaimAuthorshipEnforcementKey)
	}
	if !strings.Contains(manifest, "type: bool") {
		t.Error("the cutover key must be declared type: bool so the host forwards it as a bool")
	}
}

// TestPluginOptionsWiresTheCutoverIntoTheConstructedPlugin closes the loop the
// resolver test alone cannot: it asserts the resolved boolean actually REACHES
// the constructed plugin.
//
// This is the assertion whose absence let ADR 0001 ship inert. The option was
// correct, the predicate was correct, and nothing passed the option — a state
// every unit test in the tree was blind to, because none of them looked at the
// construction path. Applying the options to a real Plugin and reading the
// resulting mode back is the only way to see it.
func TestPluginOptionsWiresTheCutoverIntoTheConstructedPlugin(t *testing.T) {
	for _, enforce := range []bool{false, true} {
		enforce := enforce
		name := "observe"
		if enforce {
			name = "enforce"
		}
		t.Run(name, func(t *testing.T) {
			p, err := weftlocal.New(
				filepath.Join(t.TempDir(), "sdlc.db"),
				pluginOptions("/tmp/project", nil, false, enforce)...,
			)
			if err != nil {
				t.Fatalf("construct plugin: %v", err)
			}
			defer func() { _ = p.Close() }()

			if got := p.ClaimAuthorshipEnforced(); got != enforce {
				t.Errorf("ClaimAuthorshipEnforced() = %v, want %v — the resolved cutover value did not reach the plugin",
					got, enforce)
			}
		})
	}
}
