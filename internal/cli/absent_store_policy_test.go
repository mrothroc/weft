package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/storepaths"
)

func TestInitAuthAppStorePolicy(t *testing.T) {
	for _, name := range []string{"alternate", "canonical"} {
		t.Run(name, func(t *testing.T) {
			_, selected, canonical, inv := absentStoreLoaderProject(t, name == "alternate")
			a, err := initAuthApp(context.WithoutCancel(t.Context()), inv.inputs)
			if a != nil {
				t.Cleanup(func() {
					if err := a.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			if name == "alternate" {
				assertLoaderStoreRefusal(t, err, selected, canonical)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			pm := a.PluginManager()
			assertLoaderStoreGrant(t, pm, "storage", canonical)
			client := storageclient.New(plugin.NewComponentRouter(pm))
			var projects []json.RawMessage
			if err := client.SendListAndDecode(t.Context(), "list", plugin.EntityRequest{Entity: "projects"}, &projects); err != nil || projects == nil || len(projects) != 0 {
				t.Errorf("canonical absent projects = %s, %v", projects, err)
			}
			assertLoaderStoreAbsent(t, canonical)
		})
	}
}

func TestResolveWorkspacePluginsAbsentStore(t *testing.T) {
	for _, name := range []string{"alternate", "canonical"} {
		t.Run(name, func(t *testing.T) {
			root, selected, canonical, _ := absentStoreLoaderProject(t, name == "alternate")
			resolved, err := config.Resolve(root)
			if err != nil {
				t.Fatal(err)
			}
			pm := plugin.NewPluginManager()
			t.Cleanup(func() {
				if err := pm.Close(); err != nil {
					t.Error(err)
				}
			})
			err = resolveWorkspacePlugins(pm, root, "", resolved.Config, true)
			if name == "alternate" {
				assertLoaderStoreRefusal(t, err, selected, canonical)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertLoaderStoreGrant(t, pm, "storage", canonical)
			adapter := workspaceAdapter{sa: storageclient.New(plugin.NewComponentRouter(pm))}
			raw, err := adapter.send(t.Context(), "list", plugin.EntityRequest{Entity: "workspaces"})
			var rows []workspace
			if err != nil {
				t.Errorf("canonical absent workspace read: %v", err)
			} else if err := unmarshalList(raw, &rows); err != nil || rows == nil || len(rows) != 0 {
				t.Errorf("canonical absent workspace list = %s, %v", raw, err)
			}
			assertLoaderStoreAbsent(t, canonical)
		})
	}
}

func TestOneShotDaemonRouterAbsentStore(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		alternate    bool
	}{
		{name: "alternate-read", method: daemonproto.MethodWorkerList, alternate: true},
		{name: "alternate-register", method: daemonproto.MethodWorkerRegister, alternate: true},
		{name: "canonical-read", method: daemonproto.MethodWorkerList},
		{name: "canonical-supplied-root", method: daemonproto.MethodWorkerList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, selected, canonical, _ := absentStoreLoaderProject(t, tc.alternate)
			if tc.name == "canonical-supplied-root" {
				// Simulate an operator routing to a source checkout other than the
				// cwd. The admission and child must agree on the supplied root.
				root = canonicalTempDir(t)
				canonical = initializeStoreLoaderRoot(t, root)
				t.Setenv("WEFT_DB", "")
			}
			router, cleanup, err := newOneShotDaemonRouterImpl(root, "absent-store-test", tc.method)
			if cleanup != nil {
				t.Cleanup(cleanup)
			}
			if tc.alternate && tc.method == daemonproto.MethodWorkerList {
				assertLoaderStoreRefusal(t, err, selected, canonical)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.method == daemonproto.MethodWorkerRegister {
				// Routing a write must preserve the selection but stay store-free
				// until the provider receives the mutation.
				owner, ok := router.Manager().PreferredPluginForComponent("daemon")
				if !ok || owner.Discovered.Env["WEFT_DB"] != selected {
					t.Fatalf("worker write router did not retain selected store %q", selected)
				}
				assertLoaderStoreAbsent(t, selected, filepath.Dir(selected), canonical)
				return
			}
			assertLoaderStoreGrant(t, router.Manager(), "daemon", canonical)
			var raw json.RawMessage
			err = routeDaemonMethod(t.Context(), router, "worker-operator", tc.method,
				daemonproto.WorkerListParams{IncludeProcessDrains: true}, &raw, func(err error) error { return err })
			if err != nil {
				t.Errorf("canonical absent worker list: %v", err)
			} else if list, err := daemonproto.DecodeWorkerListResult(raw, true); err != nil || list.ObservedAt == nil || list.Workers == nil || len(list.Workers) != 0 {
				t.Errorf("canonical absent worker list = %s, %v", raw, err)
			}
			assertLoaderStoreAbsent(t, canonical)
		})
	}
}

func absentStoreLoaderProject(t *testing.T, alternate bool) (root, selected, canonical string, inv invocation) {
	t.Helper()
	base := canonicalTempDir(t)
	home := filepath.Join(base, "home")
	root = filepath.Join(base, "project")
	for _, path := range []string{home, root} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	t.Setenv("HOME", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(base, "runtime"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(base, "cache"))
	t.Setenv("WEFT_ADHOC_AUTHORITY_ROOT", filepath.Join(base, "authorities"))
	t.Setenv("WEFT_API_URL", "")
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	canonical = initializeStoreLoaderRoot(t, root)
	selected = canonical
	if alternate {
		selected = filepath.Join(root, "uncreated", "store.db")
	}
	t.Setenv("WEFT_DB", selected)
	inv = newInvocation()
	t.Cleanup(inv.bind(rootCmd))
	return root, selected, canonical, inv
}

func initializeStoreLoaderRoot(t *testing.T, root string) string {
	t.Helper()
	markProjectFixture(t, root)
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, ".weft", "sdlc.db")
}

func assertLoaderStoreRefusal(t *testing.T, err error, selected, canonical string) {
	t.Helper()
	var refusal *storepaths.ExpectedStoreRefusal
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), canonical) {
		t.Errorf("expected a loader refusal naming %q and %q, got %v", selected, canonical, err)
	}
	assertLoaderStoreAbsent(t, selected, filepath.Dir(selected), canonical, os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE"), os.Getenv("WEFT_RUNTIME_DIR"))
}

func assertLoaderStoreAbsent(t *testing.T, selected string, extra ...string) {
	t.Helper()
	for _, path := range append([]string{selected, selected + "-wal", selected + "-shm", selected + "-journal"}, extra...) {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) { // #nosec G703 -- test-owned temporary paths.
			t.Errorf("expected %q to stay absent, stat error = %v", path, err)
		}
	}
}

func assertLoaderStoreGrant(t *testing.T, pm *plugin.PluginManager, component, selected string) {
	t.Helper()
	binding := pm.ComponentBindings(component)[0]
	owner, ok := pm.GetPlugin(binding.Owner)
	if !ok || owner.Discovered.Manifest == nil || !owner.Discovered.Manifest.ConsumesLocalStore {
		t.Fatalf("expected active local %s fixture owner, got %+v", component, binding)
	}
	env := owner.Discovered.Env
	if env["WEFT_DB"] != selected || env[plugin.StoreAbsentReadsEnvKey] != "1" {
		t.Errorf("local %s owner launch policy: path=%q grant=%q, want %q and 1", component, env["WEFT_DB"], env[plugin.StoreAbsentReadsEnvKey], selected)
	}
}
