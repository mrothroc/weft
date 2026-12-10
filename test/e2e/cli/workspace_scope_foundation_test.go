package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_WorkspaceScopeFoundation(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, ".weft", "explicit.db")
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(e2eutil.HeadBinary(t, "workspace scope foundation"), append([]string{"--db", db}, args...)...)
		cmd.Dir = dir
		cmd.Env = e2eutil.BuildTestEnv(home, db, "WEFT_HOME="+filepath.Join(home, ".weft"))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v stderr=%s stdout=%s", args, err, func() []byte {
				if e, ok := err.(*exec.ExitError); ok {
					return e.Stderr
				}
				return nil
			}(), out)
		}
		return out
	}
	var providers []struct {
		Name       string   `json:"name"`
		Source     string   `json:"source"`
		Components []string `json:"components"`
	}
	if err := json.Unmarshal(run("plugin", "list", "-o", "json"), &providers); err != nil {
		t.Fatal(err)
	}
	owners := []string{}
	for _, p := range providers {
		for _, c := range p.Components {
			if c == "storage" {
				owners = append(owners, p.Name)
				if p.Name != "weft-local" || p.Source != "bundled" {
					t.Fatalf("wrong storage provider: %+v", p)
				}
			}
		}
	}
	if len(owners) != 1 {
		t.Fatalf("storage owners: %v", owners)
	}
	object := func(args ...string) map[string]any {
		t.Helper()
		var v map[string]any
		if err := json.Unmarshal(run(args...), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	p := object("projects", "create", "--name", "fixture")
	pid, ok := p["id"].(string)
	if !ok || len(pid) != 16 {
		t.Fatalf("local project: %v", p)
	}
	w := object("workspace", "create", "main", "--description", "fixture", "-o", "json")
	wid, ok := w["id"].(string)
	if !ok || wid == "" || w["name"] != "main" {
		t.Fatalf("workspace: %v", w)
	}
	a := object("workspace", "assign", "main", pid, "-o", "json")
	if a["workspace_id"] != wid || a["project_id"] != pid || a["workspace_name"] != "main" {
		t.Fatalf("assignment: %v", a)
	}
	if again := object("workspace", "assign", "main", pid, "-o", "json"); again["id"] != a["id"] {
		t.Fatal("duplicate assignment changed ID")
	}
	var listed []map[string]any
	if err := json.Unmarshal(run("workspace", "list", "-o", "json"), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0]["id"] != wid {
		t.Fatalf("list: %v", listed)
	}
	object("workspace", "bind", "main", "-o", "json")
	if got := object("workspace", "resolve", "-o", "json"); got["workspace"] != "main" {
		t.Fatalf("resolve: %v", got)
	}
	if got := object("workspace", "unassign", "main", pid, "-o", "json"); got["action"] != "unassigned" {
		t.Fatalf("unassign: %v", got)
	}
	object("workspace", "unassign", "main", pid, "-o", "json")
	// A new assignment after deleting the edge has a new identity, proving persistence.
	if again := object("workspace", "assign", "main", pid, "-o", "json"); again["id"] == a["id"] {
		t.Fatal("unassign did not delete persisted assignment")
	}
	object("workspace", "unbind", "-o", "json")
	if got := object("workspace", "resolve", "-o", "json"); got["action"] != "no_workspace" {
		t.Fatalf("unbind: %v", got)
	}
}
