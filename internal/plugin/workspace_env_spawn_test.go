package plugin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
)

func workspaceTestAttach(root string) ([]DiscoveredPlugin, error) {
	return AttachPluginEnvironment([]DiscoveredPlugin{{Manifest: &Manifest{}}}, "", root, coreplugin.ConfigSnapshot{})
}

func workspaceTestBinding(t *testing.T, dir, name string) {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".weft", "workspace-bindings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
	// The fixture path is encoded, not interpolated into JSON.
	data := []byte(`{"bindings":[]}`)
	if name != "" {
		data = []byte(`{"bindings":[{"name":` + quoteWorkspaceJSON(name) + `,"path":` + quoteWorkspaceJSON(dir) + `}]}`)
	}
	if err := os.WriteFile(path, data, 0600); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
}

func workspaceTestChild(t *testing.T, env map[string]string) (*RecoverableTransport, string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "child.sh")
	output := filepath.Join(dir, "env.txt")
	if err := os.WriteFile(script, []byte("printf '%s\\n' \"${WEFT_WORKSPACE+x}\" \"$WEFT_WORKSPACE\" > \"$1\"\nread line\nprintf '%s\\n' '{\"type\":\"init_response\",\"name\":\"workspace-fixture\",\"version\":\"1.0.0\",\"protocol_version\":\"1.0\",\"components\":[\"gates\"]}'\ncat >/dev/null\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rt := NewRecoverableTransport("/bin/sh", DefaultRecoveryConfig(), script, output)
	for k, v := range env {
		rt.SetEnv(k, v)
	}
	t.Cleanup(func() { _ = rt.Close() })
	if err := rt.StartForHandshake(); err != nil {
		t.Fatal(err)
	}
	return rt, output
}

func workspaceTestObserved(t *testing.T, output, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(output)
		if err == nil && strings.Count(string(b), "\n") >= 2 {
			if string(b) != "x\n"+want+"\n" {
				t.Fatalf("child WEFT_WORKSPACE = %q, want explicit %q", b, want)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("child env output not observed")
}

func TestWorkspaceEnvSpawn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_WORKSPACE", "evil")
	base := t.TempDir()
	main := filepath.Join(base, "main")
	linked := filepath.Join(base, "linked")
	detached := filepath.Join(base, "detached")
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", main)
	tree := git("-C", main, "hash-object", "-t", "tree", "-w", "--stdin")
	commit := git("-C", main, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit-tree", tree, "-m", "fixture")
	git("-C", main, "update-ref", "HEAD", commit)
	git("-C", main, "worktree", "add", "-b", "linked", linked)
	git("-C", main, "worktree", "add", "--detach", detached)
	for _, mode := range []string{"enforce", "observe"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("WEFT_PLUGIN_ENV_MODE", mode)
			for _, tc := range []struct{ name, dir, want string }{{"main", main, "bound"}, {"linked", linked, "bound"}, {"detached", detached, "bound"}, {"unbound", t.TempDir(), ""}} {
				t.Run(tc.name, func(t *testing.T) {
					workspaceTestBinding(t, main, "bound")
					t.Chdir(tc.dir)
					dp, err := workspaceTestAttach(tc.dir)
					if err != nil {
						t.Fatal(err)
					}
					_, out := workspaceTestChild(t, dp[0].Env)
					workspaceTestObserved(t, out, tc.want)
				})
			}
		})
	}
}

func TestWorkspaceEnvRecoveryKeepsAttachValue(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	workspaceTestBinding(t, dir, "first")
	dp, err := workspaceTestAttach(dir)
	if err != nil {
		t.Fatal(err)
	}
	rt, out := workspaceTestChild(t, dp[0].Env)
	workspaceTestObserved(t, out, "first")
	workspaceTestBinding(t, dir, "second")
	path := filepath.Join(os.Getenv("HOME"), ".weft", "workspace-bindings.json")
	if err := os.WriteFile(path, []byte("corrupt"), 0600); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if err := rt.restartIdle(); err != nil {
		t.Fatalf("recovery consulted bindings: %v", err)
	}
	workspaceTestObserved(t, out, "first")
	if _, err := workspaceTestAttach(dir); err == nil {
		t.Fatal("attach must reject corrupt binding")
	}
	workspaceTestBinding(t, dir, "second")
	dp, err = workspaceTestAttach(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, out = workspaceTestChild(t, dp[0].Env)
	workspaceTestObserved(t, out, "second")
}

func TestWorkspaceEnvAttachError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	workspaceTestBinding(t, dir, "ok")
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".weft", "workspace-bindings.json"), []byte("corrupt"), 0600); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
	if _, err := workspaceTestAttach(dir); err == nil {
		t.Fatal("attach must return binding lookup error")
	}
}

func quoteWorkspaceJSON(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestWorkspaceEnvManagedReload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	workspaceTestBinding(t, root, "attached")
	dir := writePluginYAML(t, "workspace-fixture", "1.0.0", "run")
	out := filepath.Join(t.TempDir(), "env.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"${WEFT_WORKSPACE+x}\" \"$WEFT_WORKSPACE\" > " + strconv.Quote(out) + "\nread line\nprintf '%s\\n' '{\"type\":\"init_response\",\"name\":\"workspace-fixture\",\"version\":\"1.0.0\",\"protocol_version\":\"1.0\",\"components\":[\"gates\"]}'\ncat >/dev/null\n"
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
	pm := NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	if err := pm.Load(attached); err != nil {
		t.Fatal(err)
	}
	if err := pm.Activate("workspace-fixture", []string{"gates"}); err != nil {
		t.Fatal(err)
	}
	workspaceTestObserved(t, out, "attached")
	workspaceTestBinding(t, root, "rebound")
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	result, err := pm.ReloadPlugin("workspace-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ReactivatedComps) != 1 {
		t.Fatalf("reload did not reactivate: %+v", result)
	}
	workspaceTestObserved(t, out, "attached")
}
