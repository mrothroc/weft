package workspacescope

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	hostplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/workspacebinding"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	contract "wefthq.dev/weft/sdlc-contract/workspacescope"
)

type testT struct{ *testing.T }

func (t testT) Run(name string, f func(contract.ConformanceT)) bool {
	return t.T.Run(name, func(s *testing.T) { f(testT{s}) })
}

func TestLocalWorkspaceConformance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := t.TempDir()
	main := filepath.Join(base, "main")
	linked := filepath.Join(base, "linked")
	detached := filepath.Join(base, "detached")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", main)
	treeCmd := exec.Command("git", "-C", main, "hash-object", "-t", "tree", "-w", "--stdin")
	tree, e := treeCmd.Output()
	if e != nil {
		t.Fatal(e)
	}
	seed := exec.Command("git", "-C", main, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit-tree", strings.TrimSpace(string(tree)), "-m", "fixture")
	commit, e := seed.Output()
	if e != nil {
		t.Fatal(e)
	}
	git("-C", main, "update-ref", "HEAD", strings.TrimSpace(string(commit)))
	git("-C", main, "worktree", "add", "-b", "linked", linked)
	git("-C", main, "worktree", "add", "--detach", detached)
	store, err := sqlite.New(filepath.Join(base, "sdlc.db"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	ids := map[string]string{}
	names := map[string]string{}
	for _, name := range []string{"p1", "p2", "p3"} {
		p, e := store.CreateProject(ctx, model.CreateProject{Name: name})
		if e != nil {
			t.Fatal(e)
		}
		ids[name] = p.ID
		names[p.ID] = name
	}
	got := contract.RunConformance(testT{t}, func(c contract.Case) contract.Result {
		wsName := "case-" + c.ID
		actualWorkspaceID := ""
		if c.Workspace.ID != "" {
			w, e := store.CreateWorkspace(ctx, model.CreateWorkspace{Name: wsName})
			if e != nil {
				t.Fatal(e)
			}
			actualWorkspaceID = w.ID
			for _, id := range c.Workspace.ProjectIDs {
				if strings.TrimSpace(id) != id || id == "" {
					seedMalformedAssignment(t, filepath.Join(base, "sdlc.db"), w.ID, id)
					continue
				}
				if _, e := store.AssignWorkspace(ctx, wsName, ids[id]); e != nil {
					t.Fatal(e)
				}
			}
		}
		bindings := &workspacebinding.Bindings{}
		if c.Bound || c.ContextError {
			bindings.Bindings = append(bindings.Bindings, workspacebinding.Binding{Name: wsName, Path: main})
		}
		if err := workspacebinding.Save(bindings); err != nil {
			t.Fatal(err)
		}
		dir := main
		if c.Topology == "linked" {
			dir = linked
		}
		if c.Topology == "detached" {
			dir = detached
		}
		req := c.Request
		if req.ProjectID != nil && *req.ProjectID != "" {
			id := ids[*req.ProjectID]
			req.ProjectID = &id
		}
		attached, err := hostplugin.AttachWorkspaceEnvironment([]hostplugin.DiscoveredPlugin{{}}, dir)
		if err != nil {
			t.Fatal(err)
		}
		input := childFixture{DB: filepath.Join(base, "sdlc.db"), Request: req, Closed: c.ContextError}
		inPath := filepath.Join(base, c.ID+"-in.json")
		outPath := filepath.Join(base, c.ID+"-out.json")
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inPath, data, 0600); err != nil {
			t.Fatal(err)
		}
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := hostplugin.NewRecoverableTransport(binary, hostplugin.DefaultRecoveryConfig(), "-test.run=^TestWorkspaceScopeChild$", "--", inPath, outPath)
		for key, value := range attached[0].Env {
			child.SetEnv(key, value)
		}
		if err := child.StartForHandshake(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = child.Close() }()
		var observed childResult
		deadline := time.Now().Add(5 * time.Second)
		for {
			data, err = os.ReadFile(outPath)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("child result: %v; stderr: %s", err, child.Stderr())
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := json.Unmarshal(data, &observed); err != nil {
			t.Fatal(err)
		}
		wantName := ""
		if c.Bound || c.ContextError {
			wantName = wsName
		}
		if !observed.Present || observed.Name != wantName {
			t.Errorf("case %s: child workspace=%q present=%v, want %q", c.ID, observed.Name, observed.Present, wantName)
		}
		result := observed.Result
		for i, id := range result.ProjectIDs {
			result.ProjectIDs[i] = names[id]
		}
		sort.Strings(result.ProjectIDs)
		if result.WorkspaceID != "" {
			if result.WorkspaceID != actualWorkspaceID || result.WorkspaceName != wsName {
				t.Errorf("case %s: wrong actual workspace: %+v", c.ID, result)
			}
			result.WorkspaceID = c.Workspace.ID
			result.WorkspaceName = c.Workspace.Name
		}
		return result
	})
	if diff := contract.DiffVerdicts(got, contract.ExpectedVerdicts()); len(diff) > 0 {
		t.Fatal(diff)
	}
}

// This child uses the actual injected environment and SQLite rows. The shared
// runner knows nothing about subprocesses, binding files or this provider.
type childFixture struct {
	DB      string
	Request contract.Request
	Closed  bool
}
type childResult struct {
	Name    string
	Present bool
	Result  contract.Result
}

func TestWorkspaceScopeChild(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-3] != "--" {
		return
	}
	data, err := os.ReadFile(args[len(args)-2]) // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
	if err != nil {
		t.Fatal(err)
	}
	var input childFixture
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	s, err := sqlite.New(input.DB, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if input.Closed {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		defer func() { _ = s.Close() }()
	}
	name, present := os.LookupEnv("WEFT_WORKSPACE")
	result := childResult{name, present, Resolve(context.Background(), s, name, input.Request)}
	data, err = json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(args[len(args)-1]+".tmp", data, 0600); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
	if err := os.Rename(args[len(args)-1]+".tmp", args[len(args)-1]); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
}

// Workspace-only implementations must still refuse zero membership without
// requiring an unrelated project capability until assignments exist.
type workspaceOnlyStore struct {
	storage.WorkspaceStore
	assignments []model.WorkspaceAssignment
}

func (s workspaceOnlyStore) GetWorkspaceByName(context.Context, string) (*model.Workspace, error) {
	return &model.Workspace{ID: "w", Name: "main"}, nil
}
func (s workspaceOnlyStore) ListWorkspaceAssignments(context.Context, string) ([]model.WorkspaceAssignment, error) {
	return s.assignments, nil
}
func TestWorkspaceProjectCapabilityNeededOnlyForAssignments(t *testing.T) {
	for _, tc := range []struct {
		name        string
		assignments []model.WorkspaceAssignment
		code        string
	}{
		{"zero", nil, contract.RequiredCode},
		{"one", []model.WorkspaceAssignment{{ProjectID: "p"}}, contract.ContextCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(context.Background(), workspaceOnlyStore{assignments: tc.assignments}, "main", contract.Request{})
			if got.Code != tc.code {
				t.Fatalf("got %+v want %s", got, tc.code)
			}
		})
	}
}

func seedMalformedAssignment(t *testing.T, path, workspaceID, projectID string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	const stamp = "2026-01-01T00:00:00.000000000Z"
	if _, err := db.Exec("INSERT INTO projects(id,name,created_at,updated_at) VALUES(?,?,?,?)", projectID, "malformed "+projectID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO workspace_assignments(id,workspace_id,project_id,created_at,updated_at) VALUES(?,?,?,?,?)", "malformed-"+workspaceID, workspaceID, projectID, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}
