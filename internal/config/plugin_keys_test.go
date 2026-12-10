package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func testKeySet() *KeySet {
	return NewKeySet([]PluginKeySpec{
		{Name: "acme.enabled", Type: PluginKeyBool},
		{Name: "acme.mode", Type: PluginKeyString},
		{Name: "acme.roots", Type: PluginKeyStringList},
	})
}

func TestKeySet_Known(t *testing.T) {
	ks := testKeySet()
	// Host keys.
	for _, k := range Keys() {
		if !ks.Known(k) {
			t.Errorf("Known(%q) = false, want true (host key)", k)
		}
	}
	// Declared plugin keys.
	if !ks.Known("acme.enabled") {
		t.Error("Known(acme.enabled) = false, want true")
	}
	// Unknown.
	if ks.Known("definitely.not.real") {
		t.Error("Known(definitely.not.real) = true, want false")
	}
	// Nil KeySet is host-only.
	var nilKS *KeySet
	if nilKS.Known("acme.enabled") {
		t.Error("nil KeySet Known(plugin key) = true, want false")
	}
	if !nilKS.Known("export.enabled") {
		t.Error("nil KeySet Known(host key) = false, want true")
	}
}

func TestNewKeySet_DropsHostKeyCollision(t *testing.T) {
	ks := NewKeySet([]PluginKeySpec{
		{Name: "export.enabled", Type: PluginKeyString}, // collides with host key
		{Name: "plugin.only", Type: PluginKeyBool},
	})
	if _, ok := ks.PluginSpec("export.enabled"); ok {
		t.Error("PluginSpec(export.enabled) accepted; a host-key collision must be dropped")
	}
	if _, ok := ks.PluginSpec("plugin.only"); !ok {
		t.Error("PluginSpec(plugin.only) dropped; want kept")
	}
}

// TestResolveWithKeys_PerKeyTierMerge proves a plugin key merges per-key with
// project-over-user precedence, identical to a host key, and that an explicit
// false in the project tier overrides a true in the user tier.
func TestResolveWithKeys_PerKeyTierMerge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	project := t.TempDir()
	ks := testKeySet()

	// user tier: true; project tier: false. Project must win.
	if err := WriteKey(home, "acme.enabled", true, ks); err != nil {
		t.Fatalf("write user tier: %v", err)
	}
	if err := WriteKey(project, "acme.enabled", false, ks); err != nil {
		t.Fatalf("write project tier: %v", err)
	}

	resolved, err := ResolveWithKeys(project, ks)
	if err != nil {
		t.Fatalf("ResolveWithKeys: %v", err)
	}
	raw, ok := resolved.PluginValues["acme.enabled"]
	if !ok {
		t.Fatal("PluginValues missing acme.enabled")
	}
	var got bool
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got != false {
		t.Errorf("resolved acme.enabled = %v, want false (project overrides user)", got)
	}
	if resolved.KeySources["acme.enabled"] != ScopeProject {
		t.Errorf("KeySource = %v, want project", resolved.KeySources["acme.enabled"])
	}
}

// TestResolveWithKeys_UserTierInheritedInProject proves a plugin key set only at
// the user tier is honored inside a project with no project value for it.
func TestResolveWithKeys_UserTierInheritedInProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	project := t.TempDir()
	// A project config must exist for the project tier to be selected.
	if err := os.MkdirAll(filepath.Join(project, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(FilePath(project), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ks := testKeySet()
	if err := WriteKey(home, "acme.mode", "fast", ks); err != nil {
		t.Fatalf("write user tier: %v", err)
	}
	resolved, err := ResolveWithKeys(project, ks)
	if err != nil {
		t.Fatalf("ResolveWithKeys: %v", err)
	}
	if resolved.KeySources["acme.mode"] != ScopeUser {
		t.Fatalf("KeySource = %v, want user (inherited)", resolved.KeySources["acme.mode"])
	}
	var got string
	if err := json.Unmarshal(resolved.PluginValues["acme.mode"], &got); err != nil {
		t.Fatal(err)
	}
	if got != "fast" {
		t.Errorf("acme.mode = %q, want fast", got)
	}
}

// TestResolveWithKeys_UnsetPluginKeyOmitted proves an unset plugin key does not
// appear in PluginValues — the fail-safe contract the forwarder relies on.
func TestResolveWithKeys_UnsetPluginKeyOmitted(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	resolved, err := ResolveWithKeys("", testKeySet())
	if err != nil {
		t.Fatalf("ResolveWithKeys: %v", err)
	}
	if _, ok := resolved.PluginValues["acme.enabled"]; ok {
		t.Error("unset plugin key appears in PluginValues; must be omitted")
	}
}

// TestWriteKey_PluginTypeCheck proves a mistyped plugin value is rejected and
// the config file is left untouched.
func TestWriteKey_PluginTypeCheck(t *testing.T) {
	root := t.TempDir()
	ks := testKeySet()
	// Seed a valid file first.
	if err := WriteKey(root, "acme.enabled", false, ks); err != nil {
		t.Fatalf("seed write: %v", err)
	}
	before, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	// A string value for a bool key must be rejected.
	if err := WriteKey(root, "acme.enabled", "notabool", ks); err == nil {
		t.Fatal("WriteKey accepted a string for a bool plugin key; want error")
	}
	after, err := os.ReadFile(FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("rejected write mutated the config file; it must be left untouched")
	}
}

// TestWriteKey_UnknownKeyRejected proves the write funnel still rejects a key
// that is neither a host key nor a declared plugin key.
func TestWriteKey_UnknownKeyRejected(t *testing.T) {
	root := t.TempDir()
	if err := WriteKey(root, "definitely.not.a.key", "x", testKeySet()); err == nil {
		t.Fatal("WriteKey accepted an undeclared key; want unknown-key error")
	}
}

// TestWriteDeleteKey_PluginRoundTrip proves a declared plugin key persists and
// can be deleted, surfacing correctly through ResolveWithKeys.
func TestWriteDeleteKey_PluginRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	ks := testKeySet()

	if err := WriteKey(root, "acme.roots", []string{"/a", "/b"}, ks); err != nil {
		t.Fatalf("write: %v", err)
	}
	resolved, err := ResolveWithKeys(root, ks)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(resolved.PluginValues["acme.roots"], &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "/a" || got[1] != "/b" {
		t.Fatalf("acme.roots = %v, want [/a /b]", got)
	}

	removed, err := DeleteKey(root, "acme.roots", ks)
	if err != nil || !removed {
		t.Fatalf("DeleteKey removed=%v err=%v", removed, err)
	}
	resolved, err = ResolveWithKeys(root, ks)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resolved.PluginValues["acme.roots"]; ok {
		t.Error("acme.roots still present after delete")
	}
}
