package authconfig

import (
	"testing"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

func declaringPlugin() []plugin.DiscoveredPlugin {
	return []plugin.DiscoveredPlugin{
		{
			Source: plugin.SourceEmbedded,
			Manifest: &plugin.Manifest{
				Name: "acme",
				ConfigKeys: []plugin.ConfigKeyDecl{
					{Name: "acme.enabled", Type: "bool"},
					{Name: "acme.roots", Type: "string_list"},
				},
			},
		},
	}
}

// TestSnapshot_ForwardsSetPluginKey proves an operator-set plugin key value is
// forwarded into the ConfigSnapshot with the right shape.
func TestSnapshot_ForwardsSetPluginKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	project := t.TempDir()

	ks := config.NewKeySet(plugin.ConfigKeySpecs(declaringPlugin()))
	if err := config.WriteKey(project, "acme.enabled", false, ks); err != nil {
		t.Fatalf("write bool key: %v", err)
	}
	if err := config.WriteKey(project, "acme.roots", []string{"/x"}, ks); err != nil {
		t.Fatalf("write list key: %v", err)
	}

	snapshot := BuildPluginConfigSnapshot(project, "", nil, declaringPlugin())
	if got := snapshot.String("acme.enabled"); got != "false" {
		t.Errorf("snapshot acme.enabled = %q, want \"false\"", got)
	}
	if roots := snapshot.StringSlice("acme.roots"); len(roots) != 1 || roots[0] != "/x" {
		t.Errorf("snapshot acme.roots = %v, want [/x]", roots)
	}
}

// TestSnapshot_OmitsUnsetPluginKey pins the fail-safe / anti-lie contract: an
// unset declared key is NOT carried in the snapshot, so the plugin applies its
// own default. The host must never fabricate a value for an unset key — that
// fabrication is the "config that lies" defect this omit-when-unset rule avoids.
func TestSnapshot_OmitsUnsetPluginKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	project := t.TempDir()

	snapshot := BuildPluginConfigSnapshot(project, "", nil, declaringPlugin())
	if snapshot.Has("acme.enabled") {
		t.Fatalf("snapshot carries unset acme.enabled = %q; it must be omitted",
			snapshot.String("acme.enabled"))
	}
}
