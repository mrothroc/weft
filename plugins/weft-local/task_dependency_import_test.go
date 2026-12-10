package weftlocal

import (
	"context"
	"testing"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDependencyImportOverride(t *testing.T) {
	p := testPlugin(t)
	env := syncinterchange.NewEnvelope()
	env.Projects = []syncinterchange.Project{{SourceID: "project", Name: "imported graph"}}
	env.Tasks = []syncinterchange.Task{
		{SourceID: "dependent", ProjectSourceID: "project", Title: "work in progress", Status: "in_progress", AssignedTo: "owner"},
		{SourceID: "prerequisite", ProjectSourceID: "project", Title: "unfinished prerequisite", Status: "todo"},
	}
	env.TaskDependencies = []syncinterchange.TaskDependency{{SourceID: "edge", TaskSourceID: "dependent", DependsOnTaskSourceID: "prerequisite"}}
	result, err := p.handleImportInterchange(t.Context(), importInterchangeParams{File: writeImportEnvelopeFileForTxnTest(t, env)})
	if err != nil {
		t.Fatal(err)
	}
	ids := unmarshalImportTxnResult(t, result).SourceToTarget
	row, err := p.store.GetTask(context.Background(), ids["dependent"])
	if err != nil {
		t.Fatal(err)
	}
	blocker, err := p.store.GetTask(context.Background(), ids["prerequisite"])
	if err != nil {
		t.Fatal(err)
	}
	edges, err := p.store.ListTaskDependencies(context.Background(), storage.TaskDependencyFilter{TaskID: row.ID})
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != model.TaskStatusInProgress || blocker.Status == model.TaskStatusCompleted || len(edges) != 1 || edges[0].DependsOnTaskID != blocker.ID {
		t.Fatalf("import did not preserve deliberate blocked active graph: %v %v %v", row, blocker, edges)
	}
}
