package install

import "testing"

// TestInstallerCapabilities pins the capability-interface contract introduced
// to stop asset-only clients from overpromising the MCP Installer surface:
//   - claude-code, codex, cursor implement BOTH MCPRegistrationInstaller and
//     AssetCapableInstaller.
//   - gemini, opencode, pi implement ONLY AssetCapableInstaller (no MCP
//     surface — pi's own docs state it ships no built-in MCP);
//     they must NOT satisfy MCPRegistrationInstaller now that the faked
//     unsupported MCP methods are deleted.
func TestInstallerCapabilities(t *testing.T) {
	cases := []struct {
		name   string
		mcp    bool
		assets bool
	}{
		{name: "claude-code", mcp: true, assets: true},
		{name: "codex", mcp: true, assets: true},
		{name: "cursor", mcp: true, assets: true},
		{name: "gemini", mcp: false, assets: true},
		{name: "opencode", mcp: false, assets: true},
		{name: "pi", mcp: false, assets: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ins, err := New(tc.name)
			if err != nil {
				t.Fatalf("New(%q): %v", tc.name, err)
			}
			if _, ok := ins.(MCPRegistrationInstaller); ok != tc.mcp {
				t.Errorf("%s MCPRegistrationInstaller = %v, want %v", tc.name, ok, tc.mcp)
			}
			if _, ok := ins.(AssetCapableInstaller); ok != tc.assets {
				t.Errorf("%s AssetCapableInstaller = %v, want %v", tc.name, ok, tc.assets)
			}
		})
	}
}

// TestMCPInstallers_ExcludesAssetOnlyClients verifies the MCPInstallers helper
// returns exactly the MCP-capable clients (in SupportedClients order) and omits
// the asset-only ones.
func TestMCPInstallers_ExcludesAssetOnlyClients(t *testing.T) {
	got := MCPInstallers()
	want := []string{"claude-code", "codex", "cursor"}
	if len(got) != len(want) {
		t.Fatalf("MCPInstallers count = %d (%v), want %d (%v)", len(got), names(toClient(got)), len(want), want)
	}
	for i, ins := range got {
		if ins.Name() != want[i] {
			t.Errorf("MCPInstallers[%d] = %q, want %q", i, ins.Name(), want[i])
		}
	}
}

// TestAssetInstallers_IncludesAllClients verifies every supported client is
// asset-capable.
func TestAssetInstallers_IncludesAllClients(t *testing.T) {
	got := AssetInstallers()
	if len(got) != len(SupportedClients) {
		t.Fatalf("AssetInstallers count = %d, want %d", len(got), len(SupportedClients))
	}
	for i, ins := range got {
		if ins.Name() != SupportedClients[i] {
			t.Errorf("AssetInstallers[%d] = %q, want %q", i, ins.Name(), SupportedClients[i])
		}
	}
}

func toClient[T ClientInstaller](in []T) []ClientInstaller {
	out := make([]ClientInstaller, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func names(in []ClientInstaller) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = v.Name()
	}
	return out
}
