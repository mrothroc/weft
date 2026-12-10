package plugin

import (
	"strings"
	"testing"
)

// TestParseManifest_ConfigKeys_ReservedRejected is the HIGH-severity guard at
// the manifest boundary: a plugin (including a synthetic, non-bundled one) that
// declares a reserved config key is rejected at parse. design.enforcement_enabled
// must never become a plugin-contributed key (a prior operator-approved decision
// keeps the needs_design gate a process-controlled fail-safe), and the auth.*
// namespace is reserved host state. This test FAILS pre-fix (the declaration was
// admitted — only host-key collisions were rejected) and PASSES with the
// reservation enforced in validateConfigKeys.
func TestParseManifest_ConfigKeys_ReservedRejected(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"design enforcement", "design.enforcement_enabled"},
		{"auth namespace", "auth.web_app_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := baseManifestYAML + "config_keys:\n  - name: " + tc.key + "\n    type: bool\n"
			_, err := ParseManifest([]byte(yaml))
			if err == nil || !strings.Contains(err.Error(), "reserved") {
				t.Fatalf("ParseManifest with config_keys %q: err = %v, want a 'reserved' rejection", tc.key, err)
			}
		})
	}
}
