package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/plugin"
)

func TestWorkspaceBindingCommonDirectory(t *testing.T) {
	base := t.TempDir()
	main := filepath.Join(base, "main")
	linked := filepath.Join(base, "linked")
	detached := filepath.Join(base, "detached")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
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
	canonical, common, err := workspaceDirectoryIdentity(main)
	if err != nil {
		t.Fatal(err)
	}
	for _, withMetadata := range []bool{false, true} {
		b := workspaceBinding{Name: "main", Path: canonical}
		if withMetadata {
			b.GitCommonDir = common
		}
		for _, dir := range []string{main, linked, detached} {
			got, ok, err := resolveWorkspaceBinding(dir, []workspaceBinding{b})
			if err != nil || !ok || got.Name != "main" {
				t.Errorf("dir=%s metadata=%v: %+v %v %v", dir, withMetadata, got, ok, err)
			}
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Chdir(main)
	if err := workspaceBindCmd.RunE(workspaceBindCmd, []string{"first"}); err != nil {
		t.Fatal(err)
	}
	bindings, err := loadBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings.Bindings) != 1 || bindings.Bindings[0].GitCommonDir != common {
		t.Fatalf("bind did not persist identity: %+v", bindings)
	}
	t.Chdir(linked)
	if err := workspaceBindCmd.RunE(workspaceBindCmd, []string{"replacement"}); err != nil {
		t.Fatal(err)
	}
	bindings, err = loadBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings.Bindings) != 1 || bindings.Bindings[0].Name != "replacement" {
		t.Fatalf("worktree bind duplicated identity: %+v", bindings)
	}
	t.Chdir(detached)
	if err := workspaceUnbindCmd.RunE(workspaceUnbindCmd, nil); err != nil {
		t.Fatal(err)
	}
	bindings, err = loadBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings.Bindings) != 0 {
		t.Fatalf("worktree unbind retained binding: %+v", bindings)
	}
	_, _, err = resolveWorkspaceBinding(linked, []workspaceBinding{{Name: "a", Path: main, GitCommonDir: common}, {Name: "b", Path: main, GitCommonDir: common}})
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("conflicting repository bindings: %v", err)
	}
}

func TestWorkspaceBindingAncestorAndMalformedGit(t *testing.T) {
	base := t.TempDir()
	child := filepath.Join(base, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	got, ok, err := resolveWorkspaceBinding(child, []workspaceBinding{{Name: "outer", Path: base}, {Name: "inner", Path: child}})
	if err != nil || !ok || got.Name != "inner" {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if err = os.WriteFile(filepath.Join(child, ".git"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = resolveWorkspaceBinding(child, []workspaceBinding{{Name: "outer", Path: base}}); err == nil {
		t.Fatal("broken Git identity fell back to ancestor")
	}
}

func TestWorkspaceBindRejectsBlankNameBeforeReadOrWrite(t *testing.T) {
	for _, name := range []string{"", " \t\n"} {
		t.Run(strconv.Quote(name), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			root := t.TempDir()
			t.Chdir(root)
			path, err := bindingsFilePath()
			if err != nil {
				t.Fatal(err)
			}
			for _, existing := range []bool{false, true} {
				var before []byte
				if existing {
					if err := saveBindings(&workspaceBindings{Bindings: []workspaceBinding{{Name: "valid", Path: root}}}); err != nil {
						t.Fatal(err)
					}
					before, err = os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
				}
				err = workspaceBindCmd.RunE(workspaceBindCmd, []string{name})
				if err == nil || !strings.Contains(err.Error(), "workspace name") {
					t.Errorf("blank bind accepted: %q err=%v", name, err)
				}
				after, readErr := os.ReadFile(path)
				if existing {
					if readErr != nil || string(before) != string(after) {
						t.Error("invalid bind changed file")
					}
				} else if !os.IsNotExist(readErr) {
					t.Error("invalid bind created file")
				}
			}
			if err := os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := workspaceBindCmd.RunE(workspaceBindCmd, []string{name}); err == nil || !strings.Contains(err.Error(), "workspace name") {
				t.Fatalf("blank name must be rejected before reading corrupt bindings: %v", err)
			}
		})
	}
}

// A bad record is isolated, and its own directory receives explicit empty context.
func TestWorkspaceBindingInvalidRecordBlastRadius(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	good, bad, unbound := t.TempDir(), t.TempDir(), t.TempDir()
	path, err := bindingsFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", " \t"} {
		data, err := json.Marshal(workspaceBindings{Bindings: []workspaceBinding{{Name: "valid", Path: good}, {Name: name, Path: bad}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		for label, dir := range map[string]string{"valid-unrelated": good, "invalid-record-directory": bad, "unbound-unrelated": unbound} {
			discovered, err := plugin.AttachWorkspaceEnvironment([]plugin.DiscoveredPlugin{{}}, dir)
			if err != nil {
				t.Fatalf("record=%q dir=%s: %v", name, label, err)
			}
			want := ""
			if label == "valid-unrelated" {
				want = "valid"
			}
			got, present := discovered[0].Env["WEFT_WORKSPACE"]
			if !present || got != want {
				t.Fatalf("record=%q dir=%s env=%q present=%v want=%q", name, label, got, present, want)
			}
			t.Logf("record=%q dir=%s env=%q present=%v", name, label, got, present)
		}
	}
}

func TestWorkspaceUnbindSkippedRecordByPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	healthy, bad := t.TempDir(), t.TempDir()
	t.Chdir(healthy)
	path, err := bindingsFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	records := workspaceBindings{Bindings: []workspaceBinding{{Name: "", Path: bad}, {Name: "healthy", Path: healthy}}}
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugin.AttachWorkspaceEnvironment([]plugin.DiscoveredPlugin{{}}, healthy); err != nil {
		t.Fatalf("healthy attach blocked repair: %v", err)
	}
	if err := workspaceUnbindCmd.Flags().Set("path", bad); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := workspaceUnbindCmd.Flags().Set("path", ""); err != nil {
			t.Error(err)
		}
		workspaceUnbindCmd.Flags().Lookup("path").Changed = false
	})
	if err := workspaceUnbindCmd.RunE(workspaceUnbindCmd, nil); err != nil {
		t.Fatal(err)
	}
	got, err := loadBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bindings) != 1 || got.Bindings[0] != records.Bindings[1] {
		t.Fatalf("repair changed good record: %+v", got)
	}
}

func TestWorkspaceRebindUpgradesLegacy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := saveBindings(&workspaceBindings{Bindings: []workspaceBinding{{Name: "legacy", Path: dir}}}); err != nil {
		t.Fatal(err)
	}
	if err := workspaceBindCmd.RunE(workspaceBindCmd, []string{"upgraded"}); err != nil {
		t.Fatal(err)
	}
	got, err := loadBindings()
	if err != nil {
		t.Fatal(err)
	}
	_, common, err := workspaceDirectoryIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bindings) != 1 || got.Bindings[0].GitCommonDir != common || got.Bindings[0].Name != "upgraded" {
		t.Fatalf("legacy not upgraded: %+v", got)
	}
}

func TestWorkspaceSkippedLegacyRepair(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	healthy, bad := t.TempDir(), t.TempDir()
	t.Chdir(healthy)
	if err := os.WriteFile(filepath.Join(bad, ".git"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	records := workspaceBindings{Bindings: []workspaceBinding{{Name: "broken", Path: bad}, {Name: "healthy", Path: healthy}}}
	if err := saveBindings(&records); err != nil {
		t.Fatal(err)
	}
	if err := workspaceBindCmd.RunE(workspaceBindCmd, []string{"replacement"}); err != nil {
		t.Fatalf("unrelated broken identity blocked rebind: %v", err)
	}
	if err := workspaceUnbindCmd.RunE(workspaceUnbindCmd, nil); err != nil {
		t.Fatalf("unrelated broken identity blocked unbind: %v", err)
	}
	got, err := loadBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bindings) != 1 || got.Bindings[0] != records.Bindings[0] {
		t.Fatalf("unrelated record changed: %+v", got)
	}
}

func TestSkippedWorkspaceBindingCannotSelectAncestorEnvironment(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := bindingsFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(workspaceBindings{Bindings: []workspaceBinding{{Name: "", Path: child}, {Name: "foreign", Path: parent}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	discovered, err := plugin.AttachWorkspaceEnvironment([]plugin.DiscoveredPlugin{{}}, child)
	if err != nil {
		t.Fatal(err)
	}
	got, present := discovered[0].Env["WEFT_WORKSPACE"]
	if !present || got != "" {
		t.Fatalf("skipped candidate selected foreign ancestor: value=%q present=%v", got, present)
	}
}
