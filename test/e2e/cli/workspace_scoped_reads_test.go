package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type workspaceReadCLI struct {
	t        *testing.T
	home, db string
}

func (h workspaceReadCLI) invoke(dir, db string, args ...string) ([]byte, []byte, error) {
	h.t.Helper()
	if len(args) > 1 && args[0] != "plugin" && args[0] != "workspace" && args[1] == "list" {
		args = append(append([]string(nil), args...), "--json")
	}
	cmd := exec.Command(e2eutil.HeadBinary(h.t, "workspaceReadCLI.invoke"), append([]string{"--db", db}, args...)...)
	cmd.Dir = dir
	cmd.Env = e2eutil.BuildTestEnv(h.home, db, "WEFT_HOME="+filepath.Join(h.home, ".weft"), "WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}
func (h workspaceReadCLI) success(dir, db string, args ...string) []byte {
	h.t.Helper()
	out, stderr, err := h.invoke(dir, db, args...)
	if err != nil {
		h.t.Fatalf("%v in %s: %v stderr=%s stdout=%s", args, dir, err, stderr, out)
	}
	return out
}
func (h workspaceReadCLI) id(dir, db string, args ...string) string {
	h.t.Helper()
	var row struct{ ID string }
	if err := json.Unmarshal(h.success(dir, db, args...), &row); err != nil {
		h.t.Fatal(err)
	}
	if len(row.ID) != 16 {
		h.t.Fatalf("expected local provider ID: %+v", row)
	}
	return row.ID
}
func (h workspaceReadCLI) localProvider(dir string) {
	h.t.Helper()
	var providers []struct {
		Name, Source string
		Components   []string
	}
	if err := json.Unmarshal(h.success(dir, h.db, "plugin", "list", "-o", "json"), &providers); err != nil {
		h.t.Fatal(err)
	}
	count := 0
	for _, p := range providers {
		for _, c := range p.Components {
			if c == "storage" {
				count++
				if p.Name != "weft-local" || p.Source != "bundled" {
					h.t.Fatalf("wrong provider: %+v", p)
				}
			}
		}
	}
	if count != 1 {
		h.t.Fatalf("storage providers=%d", count)
	}
}
func (h workspaceReadCLI) tasks(dir, source string, want []string, extra ...string) {
	h.t.Helper()
	args := append([]string{"tasks", "list"}, extra...)
	raw := h.success(dir, h.db, args...)
	var got struct {
		Items   []struct{ ID string }
		Applied struct {
			Source string
			Scope  struct {
				ProjectIDs  []string `json:"project_ids"`
				AllProjects bool     `json:"all_projects"`
			}
			Workspace *struct{ Name, ID string }
		} `json:"applied_filters"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		h.t.Fatal(err)
	}
	actual := []string{}
	for _, row := range got.Items {
		actual = append(actual, row.ID)
	}
	sort.Strings(actual)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if !reflect.DeepEqual(actual, want) || got.Applied.Source != source {
		h.t.Errorf("workspace read: rows=%v source=%q want=%v source=%q raw=%s", actual, got.Applied.Source, want, source, raw)
	}
	if source == "workspace" && (got.Applied.Workspace == nil || got.Applied.Workspace.Name != "main" || got.Applied.Workspace.ID == "") {
		h.t.Errorf("workspace echo missing: %s", raw)
	}
}
func (h workspaceReadCLI) refused(dir, db string, args ...string) {
	h.t.Helper()
	out, stderr, err := h.invoke(dir, db, args...)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 {
		h.t.Errorf("scope refusal must exit nonzero: %v stdout=%s stderr=%s", err, out, stderr)
		return
	}
	var envelope struct{ Code, Message string }
	if err := json.NewDecoder(bytes.NewReader(stderr)).Decode(&envelope); err != nil {
		h.t.Fatalf("refusal must be structured: %v stderr=%s", err, stderr)
	}
	const message = "No project scope resolved. Bind this checkout with 'weft workspace bind <workspace-name>' and assign a project, pass --project-id <project-id>, or explicitly pass --all-projects."
	if envelope.Code != "WORKSPACE_SCOPE_REQUIRED" || envelope.Message != message {
		h.t.Errorf("refusal: %+v", envelope)
	}
}

func TestCLI_WorkspaceScopedReads(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "main")
	linked := filepath.Join(base, "linked")
	detached := filepath.Join(base, "detached")
	unbound := filepath.Join(base, "unbound")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "--initial-branch=main")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "fixture")
	git("worktree", "add", "-b", "linked", linked)
	git("worktree", "add", "--detach", detached)
	for _, dir := range []string{repo, linked, detached, unbound} {
		if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	h := workspaceReadCLI{t: t, home: t.TempDir(), db: filepath.Join(repo, ".weft", "shared.db")}
	h.localProvider(repo)
	var projects, tasks []string
	for _, name := range []string{"one", "two", "foreign"} {
		p := h.id(repo, h.db, "projects", "create", "--name", name)
		projects = append(projects, p)
		tasks = append(tasks, h.id(repo, h.db, "tasks", "create", "--project-id", p, "--name", name))
	}
	h.success(repo, h.db, "workspace", "create", "main", "-o", "json")
	h.success(repo, h.db, "workspace", "assign", "main", projects[0], "-o", "json")
	h.success(repo, h.db, "workspace", "bind", "main", "-o", "json")
	for _, tc := range []struct{ name, dir string }{{"main", repo}, {"linked", linked}, {"detached", detached}} {
		t.Run(tc.name, func(st *testing.T) {
			child := h
			child.t = st
			child.localProvider(tc.dir)
			child.tasks(tc.dir, "workspace", tasks[:1])
			child.tasks(tc.dir, "explicit", tasks[2:], "--project-id", projects[2])
		})
	}
	t.Run("unbound-per-action", func(st *testing.T) {
		child := h
		child.t = st
		child.localProvider(unbound)
		for _, entity := range []string{"releases", "tasks", "epics", "journeys", "designs", "decisions"} {
			child.refused(unbound, h.db, entity, "list")
		}
		for _, entity := range []string{"decisions", "knowledge"} {
			child.refused(unbound, h.db, entity, "search", "--query", "scopeprobe")
		}
		child.tasks(unbound, "all", tasks, "--all-projects")
	})
	t.Run("different-store-refused", func(st *testing.T) {
		child := h
		child.t = st
		db := filepath.Join(linked, ".weft", "independent.db")
		child.id(linked, db, "projects", "create", "--name", "independent")
		child.refused(linked, db, "tasks", "list")
		child.success(linked, db, "workspace", "create", "main", "-o", "json")
		child.refused(linked, db, "tasks", "list")
	})
}
