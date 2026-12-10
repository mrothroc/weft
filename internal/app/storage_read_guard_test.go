package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/storepaths"
)

func TestPrepareStorageReadiness_PreopenedProjectStore(t *testing.T) {
	for _, artifact := range []string{"", storepaths.LegacyProjectDBFileName, storepaths.LegacyProjectDBFileName + "-wal", storepaths.PendingProjectArchive} {
		name := artifact
		if name == "" {
			name = "no-legacy-family"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, storepaths.DirName)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(dir, storepaths.ProjectDBFileName)
			if err := os.WriteFile(db, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if artifact != "" {
				if err := os.WriteFile(filepath.Join(dir, artifact), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			refusal := &plugin.ProtocolError{Code: "FAILED_PRECONDITION", Message: "legacy store inspection requires a project-local weft-local store"}
			ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{
				plugin.StorageMethodPing:   {result: json.RawMessage(`{"ready":true}`)},
				migrate.ProjectStoreMethod: {err: refusal},
			}}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{
				Discovered: plugin.DiscoveredPlugin{
					Manifest: &plugin.Manifest{Name: "weft-local", Transport: "stdio", ConsumesLocalStore: true},
					Source:   plugin.SourceProject,
				},
				Transport:   ft,
				State:       plugin.StateActive,
				ActiveComps: map[string]bool{"storage": true},
			})
			err := prepareStorageReadiness(plugin.NewComponentRouter(pm), db, root, true, false, false, false, os.Stat)
			if artifact == "" {
				if err != nil {
					t.Fatalf("initializing application: %v", err)
				}
				if len(ft.requests) != 1 || ft.requests[0].Method != plugin.StorageMethodPing {
					t.Fatalf("startup without a legacy family should only ping storage: %v", ft.requests)
				}
				return
			}
			if !errors.Is(err, refusal) {
				t.Fatalf("startup with %s should surface the legacy probe refusal: %v", artifact, err)
			}
		})
	}
}

func TestPrepareStorageReadiness_CanonicalAbsent(t *testing.T) {
	for _, name := range []string{"cli-read", "mcp", "canonical-write"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".weft")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{plugin.StorageMethodPing: {result: json.RawMessage(`{"ready":true}`)}}}
			db := filepath.Join(dir, "sdlc.db")
			err := prepareStorageReadiness(newStorageRouter("stdio", ft, true), db, root, name == "cli-read", true, true, false, os.Stat)
			if err != nil || len(ft.requests) != 0 {
				t.Fatalf("canonical absence pinged: err=%v calls=%d", err, len(ft.requests))
			}
			if _, err := os.Stat(db); !os.IsNotExist(err) {
				t.Fatalf("readiness materialized store: %v", err)
			}
		})
	}
}

func TestPrepareStorageReadiness_EmptyRootRefuses(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".weft")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	ft := &fakeStorageTransport{}
	err := prepareStorageReadiness(newStorageRouter("stdio", ft, true), filepath.Join(dir, "sdlc.db"), "", true, false, false, false, os.Stat)
	var refusal *ExpectedStoreRefusal
	if !errors.As(err, &refusal) || refusal.Canonical != "" || len(ft.requests) != 0 {
		t.Fatalf("empty root did not refuse before ping: %v calls=%d", err, len(ft.requests))
	}
}

func TestStoreReadPolicyEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy *canonicalStorePolicy
		local  bool
		typo   bool
		want   string
	}{
		{"cli-read", &canonicalStorePolicy{allowAbsentReads: true}, true, false, "1"},
		{"mcp", &canonicalStorePolicy{allowAbsentReads: true}, true, false, "1"},
		{"write", &canonicalStorePolicy{}, true, false, "0"},
		{"quest-only", nil, true, false, "0"},
		{"legacy-boot", nil, true, false, "0"},
		{"mcp-typo", &canonicalStorePolicy{allowAbsentReads: true}, true, true, "refuse"},
		{"remote", &canonicalStorePolicy{allowAbsentReads: true}, false, false, "0"},
		{"missing-root", &canonicalStorePolicy{allowAbsentReads: true}, true, false, "refuse"},
		{"missing-marker", &canonicalStorePolicy{allowAbsentReads: true}, true, false, "refuse"},
		{"existing-file", &canonicalStorePolicy{allowAbsentReads: true}, true, false, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv(plugin.StoreAbsentReadsEnvKey, "1")
			root := t.TempDir()
			t.Chdir(root)
			dir := filepath.Join(root, ".weft")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{}`), 0600); err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(dir, "sdlc.db")
			if tc.typo {
				db += "b"
			}
			out := filepath.Join(root, "observed")
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(root, "run")
			body := "#!/bin/sh\nprintf '%s' \"$WEFT_STORE_ABSENT_READS\" > " + strconv.Quote(out) + "\nexec " + strconv.Quote(binary) + " -test.run=^TestAppWorkspaceProtocolChild$ -- " + strconv.Quote(filepath.Join(root, "workspace")) + "\n"
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			pm := plugin.NewPluginManager()
			t.Cleanup(func() {
				if err := pm.Close(); err != nil {
					t.Errorf("close plugins: %v", err)
				}
			})
			dp := plugin.DiscoveredPlugin{Dir: root, Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: "workspace-fixture", Version: "1.0.0", Transport: "stdio", Binary: script, ConsumesLocalStore: tc.local, Components: plugin.NewComponentMap(map[string]*plugin.Component{"storage": {Enabled: true}})}}
			attached, err := plugin.AttachPluginEnvironment([]plugin.DiscoveredPlugin{dp}, db, root, coreplugin.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			if err := pm.Load(attached); err != nil {
				t.Fatal(err)
			}
			inspected := 0
			stat := func(path string) (os.FileInfo, error) { inspected++; return os.Stat(path) }
			policyRoot := root
			if tc.name == "missing-root" {
				policyRoot = ""
			}
			if tc.name == "missing-marker" {
				if err := os.Remove(filepath.Join(dir, "config.json")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "existing-file" {
				if err := os.WriteFile(db, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			allowed, err := prepareStoreReadPolicy(pm, db, policyRoot, tc.policy, stat)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.local && inspected != 0 {
				t.Fatalf("remote provider inspected disk %d times", inspected)
			}
			if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out)
			if tc.want == "refuse" {
				decoded, decodeErr := plugin.DecodeSelectedStoreReadPolicy(string(data))
				if decodeErr != nil || decoded.RefusalMessage == "" || !strings.Contains(decoded.RefusalMessage, db) {
					t.Fatalf("spawn lacks refusal: %s %v", data, decodeErr)
				}
			} else if err != nil || string(data) != tc.want {
				t.Fatalf("first spawn grant=%q want %q: %v", data, tc.want, err)
			}
			mp, _ := pm.GetPlugin("workspace-fixture")
			if mp.Discovered.Env[plugin.StoreAbsentReadsEnvKey] != string(data) {
				t.Fatal("reload snapshot differs from first spawn")
			}
			ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{plugin.StorageMethodPing: {result: json.RawMessage(`{"ready":true}`)}}}
			// A missing target leaves initialization to the first mutation. An
			// existing target still gets the readiness probe.
			if err := prepareStorageReadiness(newStorageRouter("stdio", ft, true), db, root, false, false, allowed, false, os.Stat); err != nil {
				t.Fatal(err)
			}
			wantPings := 0
			if tc.name == "existing-file" {
				wantPings = 1
			}
			if len(ft.requests) != wantPings {
				t.Errorf("readiness requests = %d, want %d", len(ft.requests), wantPings)
			}
		})
	}
}

func TestStoreReadPolicy_WriteAndQuestBoot(t *testing.T) {
	for _, name := range []string{"write", "quest-only"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			runtimeDir := t.TempDir()
			if err := os.Chmod(runtimeDir, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WEFT_RUNTIME_DIR", runtimeDir)
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			t.Setenv(plugin.StoreAbsentReadsEnvKey, "1")
			root := t.TempDir()
			t.Chdir(root)
			dir := filepath.Join(root, ".weft", "plugins", "workspace-fixture")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{}`), 0600); err != nil {
				t.Fatal(err)
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(root, "observed")
			script := filepath.Join(dir, "run")
			body := "#!/bin/sh\nprintf '%s' \"$WEFT_STORE_ABSENT_READS\" > " + strconv.Quote(out) + "\nexec " + strconv.Quote(binary) + " -test.run=^TestAppWorkspaceProtocolChild$ -- " + strconv.Quote(filepath.Join(root, "workspace")) + "\n"
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			manifest := "name: workspace-fixture\nversion: 1.0.0\ntransport: stdio\nbinary: " + script + "\nconsumes_local_store: true\ncomponents:\n  storage:\n    enabled: true\n"
			if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			// A storage-optional construction must discard even an explicitly requested read posture.
			ctx := WithCanonicalStorePolicy(context.Background(), name == "quest-only")
			resolved := &config.ResolvedConfig{Config: &config.Config{PluginsDisabled: hermeticDiskPlugins}, Scope: config.ScopeProject}
			a, err := NewWithContext(ctx, filepath.Join(root, ".weft", "sdlc.db"), root, resolved, nil, "", "", capability.New(), name != "quest-only", false, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := a.Close(); err != nil {
					t.Errorf("close app: %v", err)
				}
			})
			data, err := os.ReadFile(out)
			if err != nil || string(data) != "0" {
				t.Fatalf("%s boot granted reads: %q %v", name, data, err)
			}
		})
	}
}

func TestPrepareStorageReadiness_RefusalMessages(t *testing.T) {
	for _, name := range []string{"canonical-without-marker", "canonical-alias-without-marker", "different-path-initialized", "no-root", "canonical-initialized-without-grant"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".weft")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			canonical := filepath.Join(dir, "sdlc.db")
			selected := canonical
			if name == "different-path-initialized" || name == "canonical-initialized-without-grant" {
				if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if name == "different-path-initialized" {
				selected += "b"
			}
			if name == "canonical-alias-without-marker" {
				selected = filepath.Join(root, "alias")
				if err := os.Symlink(canonical, selected); err != nil {
					t.Fatal(err)
				}
			}
			policyRoot := root
			want := fmt.Sprintf("store %q does not exist and this project is not initialized (no .weft/config.json): run weft init", selected)
			switch name {
			case "different-path-initialized":
				want = fmt.Sprintf("store %q does not exist; the canonical store is %q. Check --db or WEFT_DB; if this directory is uninitialized, run weft init", selected, canonical)
			case "no-root":
				policyRoot = ""
				want = fmt.Sprintf("store %q does not exist; no project root is available to determine its canonical path. Check --db or WEFT_DB", selected)
			case "canonical-initialized-without-grant":
				want = fmt.Sprintf("store %q does not exist; check --db or WEFT_DB, or run a write command to initialize it", selected)
			}
			ft := &fakeStorageTransport{}
			err := prepareStorageReadiness(newStorageRouter("stdio", ft, true), selected, policyRoot, true, true, false, false, os.Stat)
			var refusal *ExpectedStoreRefusal
			if !errors.As(err, &refusal) || err.Error() != want {
				t.Fatalf("wrong missing-store refusal: got %v; want %s", err, want)
			}
			if name != "different-path-initialized" && strings.Count(err.Error(), selected) != 1 {
				t.Fatalf("refusal repeats selected path: %s", err)
			}
			if len(ft.requests) != 0 {
				t.Fatal("refusal pinged storage")
			}
			if _, err := os.Stat(canonical); !os.IsNotExist(err) {
				t.Fatalf("refusal created store: %v", err)
			}
		})
	}
}

func TestPrepareStorageReadiness_ReadPosture(t *testing.T) {
	for _, arm := range []string{"typo", "existing"} {
		t.Run(arm, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".weft")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			canonical := filepath.Join(dir, "sdlc.db")
			db := canonical + "b"
			ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{plugin.StorageMethodPing: {result: json.RawMessage(`{"ready":true}`)}}}
			if arm == "existing" {
				if err := os.WriteFile(db, []byte("existing"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := prepareStorageReadiness(newStorageRouter("stdio", ft, true), db, root, true, true, false, false, os.Stat)
			if arm == "existing" {
				if err != nil || len(ft.requests) != 1 {
					t.Fatalf("existing readiness lost ping: %v calls=%d", err, len(ft.requests))
				}
				return
			}
			var refusal *ExpectedStoreRefusal
			if !errors.As(err, &refusal) || refusal.Path != db || refusal.Canonical != canonical || len(ft.requests) != 0 {
				t.Fatalf("read typo pinged or lost paths: %v calls=%d", err, len(ft.requests))
			}
		})
	}
}

func TestPrepareStorageReadiness_PersistentStatOnly(t *testing.T) {
	for _, arm := range []string{"canonical", "typo", "uninitialized", "existing"} {
		t.Run(arm, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".weft")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if arm != "uninitialized" {
				if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			db := filepath.Join(dir, "sdlc.db")
			if arm == "typo" {
				db += "b"
			}
			if arm == "existing" {
				if err := os.WriteFile(db, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{plugin.StorageMethodPing: {result: json.RawMessage(`{"ready":true}`)}}}
			err := prepareStorageReadiness(newStorageRouter("stdio", ft, true), db, root, false, true, false, true, os.Stat)
			if err != nil || len(ft.requests) != 0 {
				t.Fatalf("persistent boot refused or opened store: %v pings=%d", err, len(ft.requests))
			}
			if arm != "existing" {
				if _, err := os.Stat(db); !os.IsNotExist(err) {
					t.Fatalf("persistent boot created store: %v", err)
				}
			}
		})
	}
}

func TestPrepareStorageReadiness_LegacySiblingLeavesOtherProvidersAlone(t *testing.T) {
	for _, transportKind := range []string{"http", "stdio"} {
		t.Run(transportKind, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, ".weft")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"config.json", "weft.db"} {
				if err := os.WriteFile(filepath.Join(state, name), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ft := &fakeStorageTransport{}
			router := newStorageRouter(transportKind, ft, transportKind == "stdio")
			path := filepath.Join(state, "sdlc.db")
			if err := prepareStorageReadiness(router, path, root, true, false, true, false, os.Stat); err != nil || len(ft.requests) != 0 {
				t.Errorf("non-owner received legacy migration inspection: %v calls=%v", err, ft.requests)
			}
		})
	}
}
