package plugin

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

func TestStoreReadEnvironment_DefaultAndAmbientIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(StoreAbsentReadsEnvKey, "1")
	for _, mode := range []PluginEnvMode{EnvModeEnforce, EnvModeObserve} {
		for _, grant := range []string{"", "0", "1"} {
			t.Run(mode.String()+"/grant="+grant, func(t *testing.T) {
				out := filepath.Join(t.TempDir(), "env.txt")
				tr := NewStdioTransportWithMode(writeEnvDumpScript(t, out), "store-env", mode)
				t.Cleanup(func() {
					if err := tr.Close(); err != nil {
						t.Errorf("close child: %v", err)
					}
				})
				if grant != "" {
					tr.SetEnv(StoreAbsentReadsEnvKey, grant)
				}
				env := readChildEnvKeys(t, tr, out)
				if env[StoreAbsentReadsEnvKey] != grant {
					t.Fatalf("child inherited grant=%q; want %q", env[StoreAbsentReadsEnvKey], grant)
				}
			})
		}
	}
	for _, key := range PluginEnvAllowlist {
		if key == StoreAbsentReadsEnvKey {
			t.Fatal("grant is ambient-allowlisted")
		}
	}
	env := BuildPluginEnvironment("", "", "", nil, nil, nil)
	if env.Env[StoreAbsentReadsEnvKey] != "0" {
		t.Fatal("default environment grants absent reads")
	}
}

func TestStoreReadEnvironment_RecoveryAndReload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	dir := writePluginYAML(t, "workspace-fixture", "1.0.0", "run")
	out := filepath.Join(t.TempDir(), "env.txt")
	db := filepath.Join(root, "selected.db")
	script := "#!/bin/sh\nprintf '%s\\n' \"$WEFT_STORE_ABSENT_READS\" \"$WEFT_DB\" > " + strconv.Quote(out) + "\nread line\nprintf '%s\\n' '{\"type\":\"init_response\",\"name\":\"workspace-fixture\",\"version\":\"1.0.0\",\"protocol_version\":\"1.0\",\"components\":[\"gates\"]}'\ncat >/dev/null\n"
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	dp, err := rediscoverFromDir(dir, SourceProject)
	if err != nil {
		t.Fatal(err)
	}
	attached, err := AttachPluginEnvironment([]DiscoveredPlugin{*dp}, "", root, coreplugin.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	attached[0].Env[StoreAbsentReadsEnvKey] = "1"
	attached[0].Env["WEFT_DB"] = db
	pm := NewPluginManager()
	t.Cleanup(func() {
		if err := pm.Close(); err != nil {
			t.Errorf("close plugins: %v", err)
		}
	})
	if err := pm.Load(attached); err != nil {
		t.Fatal(err)
	}
	if err := pm.Activate("workspace-fixture", []string{"gates"}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		data, err := os.ReadFile(out)
		if err != nil || string(data) != "1\n"+db+"\n" {
			t.Fatalf("spawn lost host grant: %q %v", data, err)
		}
	}
	check()
	t.Setenv(StoreAbsentReadsEnvKey, "0")
	mp, _ := pm.GetPlugin("workspace-fixture")
	rt, ok := mp.Transport.(*RecoverableTransport)
	if !ok {
		t.Fatal("expected recoverable stdio transport")
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if err := rt.restartIdle(); err != nil {
		t.Fatal(err)
	}
	check()
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if _, err := pm.ReloadPlugin("workspace-fixture"); err != nil {
		t.Fatal(err)
	}
	check()
}
