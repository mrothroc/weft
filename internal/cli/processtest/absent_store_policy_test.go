package processtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestAuthAbsentStorePolicy(t *testing.T) {
	for _, name := range []string{"alternate", "canonical"} {
		t.Run(name, func(t *testing.T) {
			project := newAbsentStoreCLIProject(t)
			if name == "alternate" {
				project.requireRefusal(t, "auth", "status")
				return
			}
			stdout, stderr, err := project.run(t, "", "auth", "status")
			var status struct {
				ActiveMode string `json:"active_mode"`
				LoggedIn   *bool  `json:"logged_in"`
			}
			if err != nil || json.Unmarshal([]byte(stdout), &status) != nil || status.ActiveMode == "" ||
				status.LoggedIn == nil || *status.LoggedIn {
				t.Errorf("canonical absent auth status = %s, stderr=%s, err=%v", stdout, stderr, err)
			}
			assertAbsentCLIStore(t, project.canonical)
		})
	}
}

func TestWorkspaceCLIAbsentStore(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		alternate bool
	}{
		{name: "alternate-list", args: []string{"workspace", "list"}, alternate: true},
		{name: "alternate-create", args: []string{"workspace", "create", "demo"}, alternate: true},
		{name: "canonical-list", args: []string{"workspace", "list"}},
		{name: "canonical-create", args: []string{"workspace", "create", "demo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := newAbsentStoreCLIProject(t)
			if tc.alternate && tc.args[1] == "list" {
				project.requireRefusal(t, tc.args...)
				return
			}
			override := ""
			selected := project.canonical
			if tc.alternate {
				override = filepath.Join("uncreated", "store.db")
				selected = filepath.Join(project.root, override)
			}
			stdout, stderr, err := project.run(t, override, tc.args...)
			if err != nil {
				t.Fatalf("workspace %s: %v, stdout=%s, stderr=%s", tc.args[1], err, stdout, stderr)
			}
			if tc.name == "canonical-list" {
				if !strings.Contains(stdout, "No workspaces found") || !strings.Contains(stdout+stderr, "weft workspace create") {
					t.Errorf("canonical absent workspace list omitted the empty result or guidance: %s %s", stdout, stderr)
				}
				assertAbsentCLIStore(t, project.canonical)
				return
			}
			if _, err := os.Stat(selected); err != nil {
				t.Errorf("workspace create did not create the selected store: %v", err)
			}
			if tc.alternate {
				assertAbsentCLIStore(t, project.canonical)
			}
			stdout, stderr, err = project.run(t, override, "workspace", "list")
			if err != nil || !strings.Contains(stdout, "demo") {
				t.Errorf("workspace created at selected path was not listed: %s, stderr=%s, err=%v", stdout, stderr, err)
			}
		})
	}
}

func TestWorkerListAbsentStore(t *testing.T) {
	for _, name := range []string{"alternate", "canonical"} {
		t.Run(name, func(t *testing.T) {
			project := newAbsentStoreCLIProject(t)
			if name == "alternate" {
				project.requireRefusal(t, "worker", "list")
				return
			}
			stdout, stderr, err := project.run(t, "", "worker", "list")
			if err != nil || !strings.Contains(stdout, "no local workers in runtime root") {
				t.Errorf("canonical absent worker list = %s, stderr=%s, err=%v", stdout, stderr, err)
			}
			assertAbsentCLIStore(t, project.canonical)
		})
	}
}

type absentStoreCLIProject struct {
	base, root, home, canonical string
}

func newAbsentStoreCLIProject(t *testing.T) absentStoreCLIProject {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := absentStoreCLIProject{
		base: base, root: filepath.Join(base, "project"), home: filepath.Join(base, "home"),
	}
	state := filepath.Join(project.root, ".weft")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(project.home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, storepaths.ProjectMarkerFileName), nil, 0600); err != nil {
		t.Fatal(err)
	}
	project.canonical = filepath.Join(state, "sdlc.db")
	return project
}

func (p absentStoreCLIProject) requireRefusal(t *testing.T, args ...string) {
	t.Helper()
	before := absentStoreCLIEntries(t, p.base)
	relative := filepath.Join("uncreated", "store.db")
	selected := filepath.Join(p.root, relative)
	stdout, stderr, err := p.run(t, relative, args...)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !strings.Contains(stderr, selected) ||
		!strings.Contains(stderr, p.canonical) || !strings.Contains(stderr, "Check --db or WEFT_DB") {
		t.Errorf("expected refusal naming %q and %q with a selector remedy, got stdout=%s stderr=%s err=%v",
			selected, p.canonical, stdout, stderr, err)
	}
	assertAbsentCLIStore(t, selected)
	assertAbsentCLIStore(t, p.canonical)
	after := absentStoreCLIEntries(t, p.base)
	if !slices.Equal(before, after) {
		t.Errorf("refusal changed project, runtime, home, or cache entries: before=%q after=%q", before, after)
	}
}

func (p absentStoreCLIProject) run(t *testing.T, selected string, args ...string) (string, string, error) {
	t.Helper()
	exe, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	childArgs := append([]string{"-test.run=^TestStorageReadCLIChild$", "--"}, args...)
	cmd := exec.CommandContext(ctx, exe, childArgs...)
	cmd.Dir = p.root
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "WEFT_") && !strings.HasPrefix(entry, "HOME=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env,
		"HOME="+p.home,
		"WEFT_HOME="+filepath.Join(p.home, ".weft"),
		"WEFT_RUNTIME_DIR="+filepath.Join(p.base, "runtime"),
		"WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(p.base, "cache"),
		"WEFT_ADHOC_AUTHORITY_ROOT="+filepath.Join(p.base, "authorities"),
		"WEFT_DB="+selected,
		"WEFT_API_URL=",
		"WEFT_WORKER_KEYCHAIN=off",
		"WEFT_STORAGE_TEST_CHILD=execute",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func absentStoreCLIEntries(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	if err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err == nil {
			entries = append(entries, rel)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

func assertAbsentCLIStore(t *testing.T, selected string) {
	t.Helper()
	for _, path := range []string{selected, selected + "-wal", selected + "-shm", selected + "-journal"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %q to stay absent, stat error = %v", path, err)
		}
	}
}
