package plugin

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/config"
)

func TestFilterEnabledSkipsDisabledNameAcrossSources(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	discovered := []DiscoveredPlugin{
		{Manifest: &Manifest{Name: "keep-project"}, Source: SourceProject},
		{Manifest: &Manifest{Name: "disabled"}, Source: SourceInstalled},
		{Manifest: &Manifest{Name: "disabled"}, Source: SourceBundled},
		{Manifest: &Manifest{Name: "disabled"}, Source: SourceEmbedded},
		{Manifest: &Manifest{Name: "keep-embedded"}, Source: SourceEmbedded},
	}
	root := t.TempDir()
	enabled := FilterEnabled(root, discovered, DisabledSetFromConfig([]string{"disabled"}))
	if len(enabled) != 2 || enabled[0].Manifest.Name != "keep-project" || enabled[1].Manifest.Name != "keep-embedded" {
		t.Fatalf("enabled = %v, want keep-project then keep-embedded", enabled)
	}
	for _, source := range []string{SourceInstalled, SourceBundled, SourceEmbedded} {
		want := "plugin=disabled source=" + source + " reason=plugins_disabled"
		if got := strings.Count(logs.String(), want); got != 1 {
			t.Errorf("got %d skip diagnostics for %s, want one\n%s", got, source, logs.String())
		}
	}
}

func TestDiscoverEnabledPolicy(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	for _, tc := range []struct {
		name, user, project string
		enabled             bool
	}{
		{"project_disable", `{}`, `{"plugins_disabled":["policy-fixture"]}`, false},
		{"user_inherited", `{"plugins_disabled":["policy-fixture"]}`, `{"process":"other"}`, false},
		{"project_empty_overrides", `{"plugins_disabled":["policy-fixture"]}`, `{"plugins_disabled":[]}`, true},
		{"project_replaces", `{"plugins_disabled":["policy-fixture"]}`, `{"plugins_disabled":["another"]}`, true},
		{"defaults", `{}`, `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			policyWriteConfig(t, home, tc.user)
			policyWriteConfig(t, root, tc.project)
			writeManifest(t, filepath.Join(home, ".weft", "plugins"), "policy-fixture", validManifestYAMLFor("policy-fixture"))
			found, err := DiscoverEnabled(root, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			present := false
			for _, dp := range found {
				if dp.Manifest.Name == "policy-fixture" {
					present = true
				}
			}
			if present != tc.enabled {
				t.Fatalf("policy-fixture present=%v, want %v", present, tc.enabled)
			}
		})
	}
}

func TestDiscoverEnabledConfigError(t *testing.T) {
	for _, tier := range []string{"project", "user"} {
		t.Run(tier, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			policyWriteConfig(t, root, `{}`)
			bad := root
			if tier == "user" {
				bad = home
			}
			policyWriteConfig(t, bad, `{broken`)
			found, err := DiscoverEnabled(root, nil)
			if err == nil || len(found) != 0 {
				t.Fatalf("config error must refuse discovery: error=%v plugins=%d", err, len(found))
			}
		})
	}
}

func policyWriteConfig(t *testing.T, root, body string) {
	t.Helper()
	if err := os.MkdirAll(config.ConfigDir(root), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.FilePath(root), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveDisabledSnapshot(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	policyWriteConfig(t, root, `{broken`)
	cfg := &config.Config{PluginsDisabled: []string{"policy-fixture", "", "policy-fixture"}}
	got, err := ResolveDisabledSet(root, cfg)
	if err != nil || len(got) != 1 {
		t.Fatalf("resolved snapshot lost: %v %v", got, err)
	}
	writeManifest(t, filepath.Join(home, ".weft", "plugins"), "policy-fixture", validManifestYAMLFor("policy-fixture"))
	found, err := DiscoverEnabled(root, cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, dp := range found {
		if dp.Manifest.Name == "policy-fixture" {
			t.Fatal("injected resolved disable ignored")
		}
	}
	all, err := DiscoverAllIncludingDisabled(root, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, dp := range all {
		if dp.Manifest.Name == "policy-fixture" {
			return
		}
	}
	t.Fatal("explicit enumeration omitted disabled fixture")
}

func TestDiscoverEnabledReadAndStrictErrors(t *testing.T) {
	for _, mode := range []string{"config_read", "strict_manifest"} {
		t.Run(mode, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			policyWriteConfig(t, root, `{}`)
			if mode == "config_read" {
				if err := os.Remove(config.FilePath(root)); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(config.FilePath(root), 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				writeManifest(t, filepath.Join(root, ".weft", "plugins"), "broken", "not: [valid")
			}
			found, err := DiscoverEnabled(root, nil, true)
			if err == nil || len(found) != 0 {
				t.Fatalf("%s must refuse discovery: %v %v", mode, found, err)
			}
		})
	}
}

func TestDiscoveryPropagatesTestIsolationRefusal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
	root := t.TempDir()
	for _, strict := range []bool{false, true} {
		for _, enabled := range []bool{false, true} {
			var found []DiscoveredPlugin
			var err error
			if enabled {
				found, err = DiscoverEnabled(root, nil, strict)
			} else {
				found, err = DiscoverAllIncludingDisabled(root, strict)
			}
			var isolation *TestIsolationRequiredError
			if !errors.As(err, &isolation) || len(found) != 0 {
				t.Errorf("strict=%v enabled=%v: want typed refusal, got %d plugins, %v", strict, enabled, len(found), err)
			}
		}
	}
}
