package runstate

import (
	"testing"

	"wefthq.dev/weft/core/executor"
)

// TestRunStateRecordsEngineProvenance proves the run state record written at
// init carries the run-level engine provenance: run id, executor, adapter,
// provider and effective model.
func TestRunStateRecordsEngineProvenance(t *testing.T) {
	f := newAdhocFixture(t)
	w := f.writer(t)
	want := executor.EngineProvenance{RunID: f.g.Run.RunID, Executor: "pig", Adapter: "pi", Provider: "openrouter", Model: "openrouter/deepseek/deepseek-v4.1-flash:nitro"}
	w.SetEngineProvenance(&want)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	c, err := w.ExecutionContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state, err := w.Load(t.Context(), c.Run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if state.EngineProvenance == nil {
		t.Fatalf("run state records no engine provenance: %+v", state)
	}
	if got := *state.EngineProvenance; got != want {
		t.Fatalf("run state engine provenance=%+v, want %+v", got, want)
	}
}
