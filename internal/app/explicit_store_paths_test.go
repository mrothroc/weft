package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/config"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Pin the actual pre-existing daemon path, not the obsolete sibling claim in
// CLI help: the host reader must match the plugin writer under projectRoot.
// Both real stdio provider declarations boot core-only with explicit selection.
func TestExplicitStoreSelectionPreservesCorePaths(t *testing.T) {
	for _, local := range []bool{true, false} {
		t.Run(fmt.Sprintf("consumes_local_store=%t", local), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_API_URL", "")
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			root := t.TempDir()
			selected := t.TempDir()
			db := filepath.Join(selected, "selected.db")
			t.Setenv("WEFT_DB", db)
			pluginDir := filepath.Join(root, ".weft", "plugins", "isolated-storage")
			if err := os.MkdirAll(pluginDir, 0755); err != nil {
				t.Fatal(err)
			}
			binary, err := filepath.Abs("../plugin/bundled/staged/weft-local/bin/weft-local")
			if err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf("name: isolated-storage\nversion: 0.1.0\ntransport: stdio\nbinary: %q\nconsumes_local_store: %t\ncomponents:\n  storage:\n    enabled: true\n", binary, local)
			if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{filepath.Join(root, ".weft"), selected} {
				store, err := daemonesc.NewStore(filepath.Join(dir, "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				_, createErr := store.CreateEscalation(context.Background(), &daemonesc.Escalation{TaskID: "path-proof", Question: dir})
				closeErr := store.Close()
				if createErr != nil || closeErr != nil {
					t.Fatalf("seed daemon store: %v %v", createErr, closeErr)
				}
			}
			resolved := &config.ResolvedConfig{Config: &config.Config{}, ProjectRoot: root}
			a, err := NewWithContext(context.Background(), db, root, resolved, nil, "", "", testCapReg(), false, false, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Close() })
			if got := a.componentRouter.StorageProviderConsumesLocalStore(); got != local {
				t.Fatalf("active provider local=%t; want %t", got, local)
			}
			if got := a.coreQuestBackend.dbPath; got != filepath.Join(selected, "quest.db") {
				t.Fatalf("quest path=%q; want selected sibling", got)
			}
			deps, _, subscriber := buildDaemonToolDeps(root, "", mustExecutorRegistry(t), mcp.DispatchDeps{}, nil, nil, a.componentRouter, nil, nil, runtimepath.Capture())
			if closer, ok := subscriber.(io.Closer); ok {
				t.Cleanup(func() { _ = closer.Close() })
			}
			if deps.EscalationProvider == nil {
				t.Fatal("daemon reader missing")
			}
			if closer, ok := deps.EscalationProvider.(io.Closer); ok {
				t.Cleanup(func() { _ = closer.Close() })
			}
			rows, err := deps.EscalationProvider.ListPendingEscalations(context.Background())
			if err != nil || len(rows) != 1 || rows[0].Question != filepath.Join(root, ".weft") {
				t.Fatalf("daemon reader must use project-root store, not selected sibling: rows=%v err=%v", rows, err)
			}
			t.Logf("consumes_local_store=%t: quest=%s; daemon reads %s/.weft/daemon.db (selected sibling ignored, unchanged)", local, a.coreQuestBackend.dbPath, root)
		})
	}
}
