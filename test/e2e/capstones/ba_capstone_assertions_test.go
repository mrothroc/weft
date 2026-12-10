package capstones

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func (f *baFixture) refused(t *testing.T, dir string, args []string) {
	t.Helper()
	r := e2eutil.ExecCommand(t, dir, f.cli.Env, 20*time.Second, f.cli.Binary, append([]string{"--db", f.cli.DB}, args...)...)
	if r.Code == 0 {
		t.Fatalf("expected scope refusal, exit=0 stdout=%s", r.Out)
	}
	var got struct{ Code, Message string }
	if err := json.NewDecoder(strings.NewReader(r.Err)).Decode(&got); err != nil {
		t.Fatalf("refusal JSON: %v stderr=%s", err, r.Err)
	}
	const message = "No project scope resolved. Bind this checkout with 'weft workspace bind <workspace-name>' and assign a project, pass --project-id <project-id>, or explicitly pass --all-projects."
	if got.Code != "WORKSPACE_SCOPE_REQUIRED" || got.Message != message {
		t.Fatalf("refusal boundary: %+v", got)
	}
}

func (f *baFixture) read(t *testing.T, dir, entity, source, workspace string, indices []int, args []string) {
	t.Helper()
	raw := f.at(dir).Run(t, args...).Out
	var got struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Applied struct {
			Source string `json:"source"`
			Scope  struct {
				ProjectIDs  []string `json:"project_ids"`
				AllProjects bool     `json:"all_projects"`
			} `json:"scope"`
			Workspace *struct{ ID, Name string } `json:"workspace"`
		} `json:"applied_filters"`
	}
	e2eutil.DecodeJSON(t, raw, &got)
	actual, want, projects := []string{}, []string{}, []string{}
	for _, row := range got.Items {
		actual = append(actual, row.ID)
	}
	for _, i := range indices {
		want = append(want, f.ids[entity][i])
		if source != "all" {
			projects = append(projects, f.projects[i])
		}
	}
	slices.Sort(actual)
	slices.Sort(want)
	slices.Sort(projects)
	if !reflect.DeepEqual(actual, want) {
		t.Errorf("rows=%v want=%v; foreign/project-less rows forbidden in scoped reads", actual, want)
	}
	if got.Applied.Source != source || got.Applied.Scope.AllProjects != (source == "all") || !reflect.DeepEqual(got.Applied.Scope.ProjectIDs, projects) {
		t.Errorf("applied_filters=%+v want source=%s projects=%v", got.Applied, source, projects)
	}
	if workspace != "" {
		if got.Applied.Workspace == nil || got.Applied.Workspace.Name != workspace || got.Applied.Workspace.ID == "" {
			t.Errorf("workspace echo=%+v want %s", got.Applied.Workspace, workspace)
		}
	} else if got.Applied.Workspace != nil {
		t.Errorf("unexpected workspace echo=%+v", got.Applied.Workspace)
	}
}

func (f *baFixture) report(t *testing.T) {
	t.Helper()
	db := e2eutil.OpenCapstoneDB(t, f.cli.DB)
	snapshot := func() string {
		t.Helper()
		var busy, log, checkpointed int
		if err := db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &checkpointed); err != nil || busy != 0 {
			t.Fatalf("checkpoint: busy=%d err=%v", busy, err)
		}
		return auFileSHA256(t, f.cli.DB)
	}
	before := snapshot()
	for _, extra := range [][]string{nil, {"--dry-run"}} {
		args := append([]string{"projects", "report_unassigned", "--limit", "100", "--offset", "0"}, extra...)
		var got struct {
			Found    int            `json:"found"`
			Reported int            `json:"reported"`
			ActedOn  int            `json:"acted_on"`
			DryRun   bool           `json:"dry_run"`
			Counts   map[string]int `json:"counts"`
			Items    []struct {
				EntityType         string          `json:"entity_type"`
				ID                 string          `json:"id"`
				EffectiveProjectID json.RawMessage `json:"effective_project_id"`
			} `json:"items"`
		}
		e2eutil.DecodeJSON(t, f.cli.Run(t, args...).Out, &got)
		if got.Found != 6 || got.Reported != 6 || got.ActedOn != 0 || got.DryRun != (len(extra) > 0) || len(got.Counts) != 6 {
			t.Errorf("report totals: %+v", got)
		}
		seen := map[string]string{}
		for _, item := range got.Items {
			if _, exists := seen[item.EntityType]; exists {
				t.Errorf("duplicate entity: %s", item.EntityType)
			}
			seen[item.EntityType] = item.ID
			if string(item.EffectiveProjectID) != "null" {
				t.Errorf("unassigned ownership=%s", item.EffectiveProjectID)
			}
		}
		for _, entity := range []string{"releases", "tasks", "epics", "journeys", "designs", "decisions"} {
			if got.Counts[entity] != 1 || seen[entity] != f.ids[entity][3] {
				t.Errorf("report %s: count=%d id=%s want=%s", entity, got.Counts[entity], seen[entity], f.ids[entity][3])
			}
		}
		if after := snapshot(); after != before {
			t.Errorf("report wrote store: sha256 before=%s after=%s", before, after)
		}
	}
}
