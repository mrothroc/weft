package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestPluginList_ResolvedDirectory(t *testing.T) {
	parent := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(link, "home")
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Chdir(t.TempDir())

	dir := filepath.Join(home, ".weft", "plugins", "resolved-copy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `name: sample-plugin
version: 1.0.0
transport: stdio
binary: bin/sample
components:
  gates:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	wantDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		json bool
	}{
		{name: "table"},
		{name: "verbose table", args: []string{"--verbose"}},
		{name: "json", args: []string{"--output-format", "json"}, json: true},
		{name: "legacy json", args: []string{"--output", "json"}, json: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := pluginListV2Cmd()
			cmd.Flags().Bool("verbose", false, "")
			cmd.SetArgs(tc.args)
			var runErr error
			out := captureStdout(t, func() { runErr = cmd.Execute() })
			if runErr != nil {
				t.Fatal(runErr)
			}
			if !tc.json {
				for _, line := range strings.Split(out, "\n") {
					if strings.HasPrefix(line, "sample-plugin ") && strings.HasSuffix(line, wantDir) {
						return
					}
				}
				t.Fatalf("table has no sample-plugin row with directory %q:\n%s", wantDir, out)
			}
			var rows []struct {
				Name      string `json:"name"`
				Directory string `json:"directory"`
			}
			if err := json.Unmarshal([]byte(out), &rows); err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.Name == "sample-plugin" && row.Directory == wantDir {
					return
				}
			}
			t.Fatalf("JSON has no sample-plugin row with directory %q: %s", wantDir, out)
		})
	}
}

// TestPluginList_UsesLoaderDiscovery pins the list command to the loader's
// discovery path. weft plugin list must derive its rows from
// plugin.DiscoverAllIncludingDisabled (disk -> bundled -> embedded, deduped) — the exact
// inventory underlying enabled discovery — and NOT from a separate
// embedded-only scan (the historical bug that mislabeled the bundled
// weft-local plugin as SOURCE=embedded). If this fails, the SOURCE column can
// drift from the resolved tier again.
func TestPluginList_UsesLoaderDiscovery(t *testing.T) {
	got := reflect.ValueOf(pluginListDiscoverAllIncludingDisabled).Pointer()
	want := reflect.ValueOf(plugin.DiscoverAllIncludingDisabled).Pointer()
	if got != want {
		t.Fatalf("plugin list must source rows from plugin.DiscoverAllIncludingDisabled (the loader's discovery path); got a different function, which reintroduces the embedded-only-scan drift bug")
	}
}

// TestPluginList_SourceMatchesLoaderResolvedTier proves the listing reports
// the loader-resolved tier for each plugin (not a hardcoded/embedded-only
// value). The expectation is derived from plugin.DiscoverAllIncludingDisabled, so when the real
// bundled binary is staged (make test / CI) weft-local resolves to bundled and
// the listing must agree; the pre-fix embedded-only scan would report embedded
// and fail this assertion.
func TestPluginList_SourceMatchesLoaderResolvedTier(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())

	root := findProjectRoot()
	loaderRows, err := plugin.DiscoverAllIncludingDisabled(root)
	if err != nil {
		t.Fatalf("DiscoverAllIncludingDisabled: %v", err)
	}
	wantSource := make(map[string]string, len(loaderRows))
	for _, dp := range loaderRows {
		if dp.Manifest != nil {
			wantSource[dp.Manifest.Name] = dp.Source
		}
	}

	cmd := pluginListV2Cmd()
	if err := cmd.Flags().Set("output", "json"); err != nil {
		t.Fatalf("set output flag: %v", err)
	}
	var runErr error
	out := captureStdout(t, func() {
		runErr = cmd.RunE(cmd, nil)
	})
	if runErr != nil {
		t.Fatalf("plugin list run: %v", runErr)
	}

	var infos []pluginInfo
	if err := json.Unmarshal([]byte(out), &infos); err != nil {
		t.Fatalf("parse json output %q: %v", out, err)
	}
	if len(infos) == 0 {
		t.Fatal("plugin list returned no rows")
	}
	for _, info := range infos {
		want, ok := wantSource[info.Name]
		if !ok {
			t.Errorf("listing reported plugin %q that the loader did not discover", info.Name)
			continue
		}
		if info.Source != want {
			t.Errorf("plugin %q SOURCE = %q, but loader resolved tier = %q (listing must report the loader-resolved tier)", info.Name, info.Source, want)
		}
	}
}
