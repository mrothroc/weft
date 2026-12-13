package mcp

import (
	"testing"

	"wefthq.dev/weft/internal/capability"
)

func TestAuthEffectiveProviderTrust(t *testing.T) {
	reg := capability.New()
	if err := reg.ReplaceNamespace("manifest", []capability.Capability{
		{Name: "x", Source: "a", SourceRank: 3, Composable: true},
		{Name: "x", Source: "b", SourceRank: 1, Trust: capability.TrustCloud, Composable: true},
	}); err != nil {
		t.Fatal(err)
	}
	status := (&AuthTool{capReg: reg}).baseStatus()
	providers := status["capabilities"].([]map[string]string)
	if status["sovereignty"] != "CLOUD" || len(providers) != 2 || providers[1]["source"] != "b" || providers[1]["trust"] != "cloud" {
		t.Fatalf("secondary missing: %v", status)
	}
}
