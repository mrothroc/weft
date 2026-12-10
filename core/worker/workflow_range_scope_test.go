package worker

import (
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestRangeNativeScopeAcrossFreshWorkspaces(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	c := executor.RunStateContext{ScopeID: "source-repository", Subject: executor.RunStateSubject{Owner: "owner", Store: "store", TaskRef: "item"}, AuthorRef: "author", Workflow: executor.RunStateWorkflow{SHA256: "definition"}}
	runner := &WorkflowRunner{rangePlan: &WorkflowRangePlan{}}
	first, err := runner.stagePortabilityScope(c, "old-worktree", "engine", "adapter", "author")
	if err != nil {
		t.Fatal(err)
	}
	second, err := runner.stagePortabilityScope(c, "new-worktree", "engine", "adapter", "author")
	if err != nil || first != second {
		t.Fatal("fresh worktree severed certified scope", err)
	}
	for _, change := range []func(*executor.RunStateContext){func(c *executor.RunStateContext) { c.ScopeID = "foreign" }, func(c *executor.RunStateContext) { c.Subject.Owner = "foreign" }, func(c *executor.RunStateContext) { c.Subject.Store = "foreign" }, func(c *executor.RunStateContext) { c.Subject.TaskRef = "foreign" }, func(c *executor.RunStateContext) { c.Workflow.SHA256 = "foreign" }} {
		foreign := c
		change(&foreign)
		scope, err := runner.stagePortabilityScope(foreign, "new-worktree", "engine", "adapter", "author")
		if err != nil || scope == first {
			t.Fatal("foreign subject gained native portability", err)
		}
	}
	for _, parts := range [][3]string{{"other-engine", "adapter", "author"}, {"engine", "other-adapter", "author"}, {"engine", "adapter", "other-author"}} {
		scope, err := runner.stagePortabilityScope(c, "new-worktree", parts[0], parts[1], parts[2])
		if err != nil || scope == first {
			t.Fatal("foreign engine or principal gained portability", err)
		}
	}
	runner.rangePlan = nil
	a, err := runner.stagePortabilityScope(c, "old-worktree", "engine", "adapter", "author")
	if err != nil {
		t.Fatal(err)
	}
	b, err := runner.stagePortabilityScope(c, "new-worktree", "engine", "adapter", "author")
	if err != nil || a == b {
		t.Fatal("legacy worktree binding changed", err)
	}
}
