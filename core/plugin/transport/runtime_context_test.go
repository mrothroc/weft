package transport

import (
	"encoding/json"
	"testing"
)

const multipleProviders = `{
	"version": 1,
	"recipient": {"plugin_id": "alpha", "discovery_source": "bundled"},
	"component_owners": {
		"first": {"plugin_id": "alpha", "discovery_source": "bundled"},
		"second": {"plugin_id": "beta", "discovery_source": "project"}
	},
	"capabilities": {
		"example:inspect": [
			{"plugin_id": "alpha", "discovery_source": "bundled", "component": "first"},
			{"plugin_id": "beta", "discovery_source": "project", "component": "second"}
		]
	}
}`

func TestRuntimeContextMultipleProviders(t *testing.T) {
	got, err := DecodeRuntimeContext(json.RawMessage(multipleProviders))
	if err != nil {
		t.Fatal(err)
	}
	providers := got.Capabilities["example:inspect"]
	if len(providers) != 2 || providers[0].PluginID != "alpha" || providers[1].PluginID != "beta" {
		t.Fatalf("providers = %+v", providers)
	}
}

func TestRuntimeContextNegotiation(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{"1.1", true}, {"1.2.3", true}, {"1.0", false}, {"1", false},
		{"2.0", false}, {"1.01", false}, {"1.1.", false}, {"1.4294967296", false},
	} {
		if got := SupportsRuntimeContext("1.1", tc.version); got != tc.want {
			t.Errorf("peer %s: got %v, want %v", tc.version, got, tc.want)
		}
		if got := SupportsRuntimeContext(tc.version, "1.1"); got != tc.want {
			t.Errorf("host %s: got %v, want %v", tc.version, got, tc.want)
		}
	}
}
