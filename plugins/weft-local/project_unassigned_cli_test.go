package weftlocal

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

func TestProjectUnassignedSchemaCLI(t *testing.T) {
	projectRoot, path := initializedLazyStoreProject(t)
	p, err := New(path, WithProjectRoot(projectRoot))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	raw, err := os.ReadFile("schemas/projects.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	if err := pluginproxy.Register(root, []app.ActiveBundleTool{{Name: "projects", OwnerPlugin: "weft-local", Component: "tools", Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema), Transport: renameTransport{p: p, t: t}}}); err != nil {
		t.Fatal(err)
	}
	root.SetArgs([]string{"projects", "report_unassigned", "--dry-run", "--limit", "1", "--offset", "0"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("plugin-schema CLI: %v %s", err, &out)
	}
	var got unassignedResponse
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("CLI JSON: %v %s", err, &out)
	}
	if got.Found != 0 || got.ActedOn != 0 || !got.DryRun || got.Pagination.Limit != 1 || len(got.Counts) != 6 {
		t.Fatalf("CLI/lazy-store round-trip: %+v", got)
	}
	t.Log("weft-local schema -> real CLI proxy -> local handler -> lazy SQLite snapshot report")
}

func TestProjectUnassignedMissingParents(t *testing.T) {
	f := newReadScopeFixture(t)
	owner := "p1"
	for _, entity := range []string{"journeys", "designs"} {
		id := seedReadCandidate(t, f, entity, scope.ReadRow{ParentBacked: true, Ownership: scope.Ownership{Present: true, Value: &owner, ParentPresent: false}})
		v := reportUnassigned(t, f.plugin, map[string]any{})
		found := false
		reason := map[string]string{"journeys": "missing_epic", "designs": "missing_task"}[entity]
		for _, item := range v.Items {
			if item.ID == id {
				found = true
				if item.Reason != reason {
					t.Fatalf("%s reason=%s", entity, item.Reason)
				}
			}
		}
		if !found {
			t.Fatalf("missing-parent %s absent from report", entity)
		}
	}
}
