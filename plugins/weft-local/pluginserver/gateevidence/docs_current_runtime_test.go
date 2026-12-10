package gateevidence_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/bundledcache"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// Exercise the real gate and a repository generator invoking a cold host binary.
// The parent server is in-process so it cannot prewarm the nested host's cache.
func TestDocsCurrentGeneratorRuntimeIsolation(t *testing.T) {
	cacheEnv := docsGeneratorGoCacheEnv(t) // Resolve before either fixture changes HOME.
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprint(explicit), func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("WEFT_LEAK_PROBE", "secret")
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", "")
			t.Setenv(runtimepath.Env, filepath.Join(t.TempDir(), "pool"))
			layout, err := runtimepath.Current()
			if err != nil {
				t.Fatal(err)
			}
			cache := layout.BundledCache()
			if explicit {
				base := filepath.Join(t.TempDir(), "cache")
				t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", base)
				cache = bundledcache.OverrideRoot(base)
			}
			binary := docsGeneratorHost(t, cacheEnv)
			t.Setenv("PATH", filepath.Dir(binary)+string(os.PathListSeparator)+os.Getenv("PATH"))
			seedDocsWorkspace(t, root, true)
			docregionstest.WriteGenerator(t, root, "generate.sh", "#!/bin/sh\nprintf '%s\\n' \"$WEFT_RUNTIME_DIR\" \"$WEFT_BUNDLED_PLUGIN_CACHE\" \"$WEFT_LEAK_PROBE\" > generator-env\nweft plugin list > /dev/null || exit $?\nprintf 'current\\n'\n")
			server := servertest.NewServer(t, root)
			response := servertest.StdioRoundtrip(t, server, "gates", "evaluate", json.RawMessage(`{"gate_name":"docs_current","evidence_json":"{}"}`))
			servertest.AssertNoProtocolError(t, response)
			var result struct {
				Passed bool `json:"passed"`
			}
			if err := json.Unmarshal(response.Result, &result); err != nil || !result.Passed {
				t.Fatalf("nested generator gate failed: %s %v", response.Result, err)
			}
			observed, err := os.ReadFile(filepath.Join(root, "generator-env"))
			if err != nil {
				t.Fatal(err)
			}
			want := os.Getenv(runtimepath.Env) + "\n" + os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE") + "\n\n"
			if string(observed) != want {
				t.Fatalf("generator paths %q want %q", observed, want)
			}
			entries, err := os.ReadDir(cache)
			if err != nil || len(entries) == 0 {
				t.Fatalf("nested host did not materialize cold cache: %v %v", entries, err)
			}
			found := false
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "weft-local") {
					found = true
				}
			}
			if !found {
				t.Fatal("nested host did not materialize bundled local plugin")
			}
			if _, err := os.Lstat(filepath.Join(home, ".weft")); !os.IsNotExist(err) {
				t.Fatalf("nested host wrote sentinel HOME: %v", err)
			}
		})
	}
}
