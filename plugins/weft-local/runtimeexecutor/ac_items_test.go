package runtimeexecutor

import (
	"context"
	"testing"

	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestCountAcceptanceItems(t *testing.T) {
	tests := []struct {
		name string
		ac   string
		want int
	}{
		{name: "empty", ac: "", want: 0},
		{name: "no ordinals", ac: "Per item: fix or dispose with reasoning.", want: 0},
		{name: "inline list", ac: "1. first 2. second 3. third", want: 3},
		{name: "line start list", ac: "1. first\n2. second\n3. third", want: 3},
		{name: "mixed inline and line start", ac: "1. one 2. two\n3. three\n4. four 5. five", want: 5},
		{name: "paren delimiter", ac: "1) one 2) two 3) three", want: 3},
		{name: "numbered after opening punctuation", ac: "(1. one) (2. two) (3. three)", want: 3},
		{name: "version number and decimal are not items", ac: "Upgrade to v1.2 and wait 0.5 s, then see section 3.4", want: 0},
		{name: "digits attached to a word are not items", ac: "sha1. alpha 2. beta", want: 0},
		{name: "version then real list", ac: "1. bump v2.3 2. run 0.5 s 3. done", want: 3},
		{name: "out of order", ac: "1. one 3. three 2. two", want: 1},
		{name: "stray 2 only", ac: "2. orphan item", want: 0},
		{name: "restart counts the second run", ac: "1. one 2. two 1. one again 2. two again 3. three", want: 3},
		{name: "ordinal without trailing whitespace is not an item", ac: "1.foo 2.bar", want: 0},
		{name: "single item", ac: "1. just one", want: 1},
		{name: "run must start at 1: 9,10,11 is not a run", ac: "9. nine 10. ten 11. eleven", want: 0},
		{name: "two digit ordinals", ac: "1. a 2. b 3. c 4. d 5. e 6. f 7. g 8. h 9. i 10. j", want: 10},
		{
			name: "real AC: 1000000000000023 (4 items)",
			ac: "1. A transient open failure is retried on a later call; IncompatibleDatabaseError / " +
				"SchemaVersionMismatchError stay fatal and latched. 2. Dispatcher construction and " +
				"storage:local capability registration still happen exactly once (test asserts a single " +
				"registration across a failed-then-successful open). 3. Mutation proof both directions. " +
				"4. make check rc 0 on the merged tree.",
			want: 4,
		},
		{
			name: "real AC: 1000000000000024 (2 items)",
			ac: "1. Every guidance command template that names an action includes that action's " +
				"required parameters (a test walks the guidance constructors and validates each " +
				"emitted command against the action schema's required list). 2. make check rc 0.",
			want: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := countAcceptanceItems(tt.ac); got != tt.want {
				t.Fatalf("countAcceptanceItems(%q) = %d, want %d", tt.ac, got, tt.want)
			}
		})
	}
}

func TestACItemsComplexity(t *testing.T) {
	tests := []struct {
		n    int
		want int
	}{
		{n: 0, want: 0},
		{n: 1, want: 0},
		{n: 2, want: 0},
		{n: 3, want: 1},
		{n: 5, want: 1},
		{n: 6, want: 2},
		{n: 7, want: 2},
		{n: 20, want: 2},
	}
	for _, tt := range tests {
		if got := acItemsComplexity(tt.n); got != tt.want {
			t.Fatalf("acItemsComplexity(%d) = %d, want %d", tt.n, got, tt.want)
		}
	}
}

// TestSDLCHydrator_ComplexitySignalIncludesAcceptanceItems is the regression
// test for this task: the routing signal must rise with the number of numbered
// AC items weft actually writes, as a delta measured against the same task with
// no numbered items.
func TestSDLCHydrator_ComplexitySignalIncludesAcceptanceItems(t *testing.T) {
	const withItems = "1. one 2. two 3. three 4. four 5. five 6. six"
	const withoutItems = "Do the thing carefully with no numbered items at all."

	hydrate := func(ac string) int {
		store := &mockSDLCStore{
			tasks:    map[string]*model.Task{"t1": {ID: "t1", Status: model.TaskStatusTodo, AcceptanceCriteria: ac}},
			projects: map[string]*model.Project{},
			releases: map[string]*model.Release{},
			designs:  map[string]*model.Design{},
			deps:     map[string][]model.TaskDependency{},
		}
		quest, err := (&SDLCHydrator{store: store}).Hydrate(context.Background(), map[string]any{"task_id": "t1"})
		if err != nil {
			t.Fatalf("Hydrate: %v", err)
		}
		sig, _ := quest.Context.Extra[WeftComplexitySignalKey].(int)
		return sig
	}

	base := hydrate(withoutItems)
	got := hydrate(withItems)
	wantDelta := acItemsComplexity(6)
	if got != base+wantDelta {
		t.Fatalf("complexity signal = %d, want %d (base %d + %d AC-item points)", got, base+wantDelta, base, wantDelta)
	}
	if wantDelta == 0 {
		t.Fatal("test is vacuous: acItemsComplexity(6) is 0")
	}
}

// TestRouterScoreRisesWithAcceptanceItems pins that the plugin's signal reaches
// the host scorer through the neutral Extra key with the host router unchanged.
func TestRouterScoreRisesWithAcceptanceItems(t *testing.T) {
	router := scheduler.NewWorkRouter(scheduler.DefaultRoutingRules())
	scoreWith := router.Score(questWithSignal(acItemsComplexity(6)))
	scoreWithout := router.Score(questWithSignal(0))
	if scoreWith != scoreWithout+acItemsComplexity(6) {
		t.Fatalf("router score = %d, want %d (base %d + %d)", scoreWith, scoreWithout+acItemsComplexity(6), scoreWithout, acItemsComplexity(6))
	}
}

// questWithSignal builds the minimal quest a hydrator would hand the router,
// carrying only the reserved neutral complexity signal.
func questWithSignal(sig int) *executor.Quest {
	return &executor.Quest{
		Task:    executor.TaskIdentity{ID: "t1", Priority: "low"},
		Context: executor.ExecutionContext{Extra: map[string]any{WeftComplexitySignalKey: sig}},
	}
}
