package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestWorkflowStateMappingAndDisposition(t *testing.T) {
	_, store := newPluginTestTaskService(t)
	def, err := NewWorkflowProcessDefinitionLookup(store, "").ProcessDefinitionForTask(context.Background(), &model.Task{})
	if err != nil {
		t.Fatal(err)
	}
	intents, err := workflowStateIntents(def)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]model.TaskStatus{"claimed": model.TaskStatusClaimed, "needs_design": model.TaskStatusNeedsDesign, "design_ready": model.TaskStatusDesignReady, "ready_for_implementation": model.TaskStatusReadyForImplementation, "design_resume": model.TaskStatusReadyForImplementation, "design_claimed": model.TaskStatusClaimed, "implement_design": model.TaskStatusInProgress, "in_progress": model.TaskStatusInProgress}
	if !reflect.DeepEqual(intents, want) {
		t.Fatalf("stock projection=%v want %v", intents, want)
	}
	for state := range def.States {
		if _, mapped := want[state]; !mapped && intents[state] != "" {
			t.Errorf("observation state %q mapped to %q", state, intents[state])
		}
	}
	statuses := []model.TaskStatus{model.TaskStatusClaimed, model.TaskStatusNeedsDesign, model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation, model.TaskStatusInProgress}
	allowed := map[[2]model.TaskStatus]bool{
		{model.TaskStatusInProgress, model.TaskStatusClaimed}:             false,
		{model.TaskStatusReadyForImplementation, model.TaskStatusClaimed}: true, {model.TaskStatusClaimed, model.TaskStatusNeedsDesign}: true,
		{model.TaskStatusDesignReady, model.TaskStatusNeedsDesign}: false, {model.TaskStatusReadyForImplementation, model.TaskStatusNeedsDesign}: false,
		{model.TaskStatusNeedsDesign, model.TaskStatusDesignReady}: true, {model.TaskStatusReadyForImplementation, model.TaskStatusDesignReady}: false,
		{model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation}: true, {model.TaskStatusClaimed, model.TaskStatusInProgress}: true,
	}
	for _, from := range statuses {
		for _, to := range append(statuses[:len(statuses):len(statuses)], "") {
			changed, ok := workflowStateDisposition(from, to)
			wantChanged, wantOK := allowed[[2]model.TaskStatus{from, to}]
			if from == to || to == "" {
				wantChanged, wantOK = false, true
			}
			if changed != wantChanged || ok != wantOK {
				t.Errorf("%s -> %s got changed=%v allowed=%v", from, to, changed, ok)
			}
		}
	}
	// Rename the workflow states while keeping their metadata and edges.
	renamed := &process.ProcessDefinition{States: map[string]process.State{}, Transitions: map[string][]string{}}
	for name, state := range def.States {
		state.Name = "opaque_" + name
		if state.ClaimTarget != "" {
			state.ClaimTarget = "opaque_" + state.ClaimTarget
		}
		renamed.States[state.Name] = state
	}
	for from, targets := range def.Transitions {
		for _, to := range targets {
			renamed.Transitions["opaque_"+from] = append(renamed.Transitions["opaque_"+from], "opaque_"+to)
		}
	}
	for _, b := range def.GateBindings {
		b.From = "opaque_" + b.From
		b.To = "opaque_" + b.To
		renamed.GateBindings = append(renamed.GateBindings, b)
	}
	mapped, err := workflowStateIntents(renamed)
	if err != nil {
		t.Fatal(err)
	}
	for state, intent := range want {
		if mapped["opaque_"+state] != intent {
			t.Errorf("role inferred by name: %v", mapped)
		}
	}
	for _, mode := range []string{"ambiguous", "missing_gate"} {
		t.Run(mode, func(t *testing.T) {
			copyDef := *def
			copyDef.States = map[string]process.State{}
			for k, v := range def.States {
				copyDef.States[k] = v
			}
			switch mode {
			case "ambiguous":
				copyDef.GateBindings = append(append([]process.GateBinding{}, def.GateBindings...), process.GateBinding{From: "needs_design", To: "claimed"})
			case "missing_gate":
				copyDef.GateBindings = nil
			}
			got, err := workflowStateIntents(&copyDef)
			if mode == "ambiguous" {
				if !errors.Is(err, model.ErrInvalid) {
					t.Fatalf("invalid roles admitted: %v", err)
				}
				return
			}
			// An ungated design state keeps its design role. It derives no
			// design_ready/ready_for_implementation intent, and entry is legal.
			if err != nil {
				t.Fatalf("ungated design state must not refuse the definition: %v", err)
			}
			if got["needs_design"] != model.TaskStatusNeedsDesign {
				t.Fatalf("ungated design state lost its design role: %v", got)
			}
			for state, intent := range got {
				if intent == model.TaskStatusDesignReady || intent == model.TaskStatusReadyForImplementation {
					// An explicit projection survives missing gates; unmarked
					// states must still never gain an inferred approval role.
					projection := copyDef.States[state].StatusProjection
					if projection == "" || intent != model.TaskStatus(projection) {
						t.Errorf("ungated definition derived %q for state %q", intent, state)
					}
				}
			}
		})
	}
}

func TestWorkflowStateEntryCountsAndProgress(t *testing.T) {
	base, store := newPluginTestTaskService(t)
	id := createProjectForPluginTasks(t, store)
	ctx := context.Background()
	row, err := base.Create(ctx, model.CreateTask{ProjectID: id, Title: "counted entry"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	checks := 0
	svc := NewTaskService(DepsFromFullStore(store),
		WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { checks++; return nil }))
	if _, err := svc.LogProgress(ctx, row.ID, "owner", 47, "working"); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", "in_progress"); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", "in_progress"); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", "verified"); err != nil {
		t.Fatal(err)
	}
	if checks != 1 {
		t.Errorf("entry checks=%d want one", checks)
	}
	history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: row.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 {
		t.Errorf("duplicate entry changed lifecycle history: %v", history)
	}
	progress, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: row.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range progress {
		if r.Percentage != 47 {
			t.Errorf("receipt reset percentage: %+v", r)
		}
	}
	for _, actor := range []string{"", "wrong"} {
		if err := svc.EnterWorkflowState(ctx, row.ID, actor, "", "verified"); !errors.Is(err, model.ErrForbidden) {
			t.Errorf("owner mismatch admitted: %v", err)
		}
	}
	if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", "unknown"); !errors.Is(err, model.ErrInvalid) {
		t.Errorf("unknown state admitted: %v", err)
	}
	if err := base.EnterWorkflowState(ctx, row.ID, "owner", "", "verified"); !errors.Is(err, model.ErrInvalid) {
		t.Errorf("missing wiring admitted: %v", err)
	}
}

// A run traverses gated workflow edges (in_progress -> verified -> reviewing)
// whose states have no status projection, so the task status stays in_progress.
// Every traversed edge must still reach list_status_history so an auditor can
// correlate it with the gate evaluations recorded on the same edge.
func TestWorkflowStateTraversedEdgesRecordStatusHistory(t *testing.T) {
	base, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	ctx := context.Background()
	row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "traversed edges"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	svc := NewTaskService(DepsFromFullStore(store),
		WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")),
		WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")),
		WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }))
	if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", "in_progress"); err != nil {
		t.Fatal(err)
	}
	edges := [][2]string{{"in_progress", "verified"}, {"verified", "reviewing"}}
	for _, edge := range edges {
		if err := svc.EnterWorkflowState(ctx, row.ID, "owner", edge[0], edge[1]); err != nil {
			t.Fatalf("enter %s from %s: %v", edge[1], edge[0], err)
		}
	}
	history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: row.ID, Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	byReason := map[string]model.StatusTransition{}
	for _, h := range history {
		byReason[h.Reason] = h
	}
	for _, edge := range edges {
		wantReason := "workflow entered " + edge[1] + " from " + edge[0]
		got, ok := byReason[wantReason]
		if !ok {
			t.Fatalf("status history missing %q: %+v", wantReason, history)
		}
		if got.FromStatus != string(model.TaskStatusInProgress) || got.ToStatus != string(model.TaskStatusInProgress) {
			t.Errorf("%s recorded %s->%s, want the unchanged current status on both sides", wantReason, got.FromStatus, got.ToStatus)
		}
	}
	// Entering the terminal state must not duplicate the completion row
	// (in_progress -> completed) that task completion writes.
	if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "reviewing", "completed"); err != nil {
		t.Fatal(err)
	}
	done, err := svc.Complete(ctx, row.ID, "owner", "done")
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != model.TaskStatusCompleted {
		t.Fatalf("completion status=%s", done.Status)
	}
	after, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: row.ID, Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	terminalRows := 0
	for _, h := range after {
		if h.ToStatus == string(model.TaskStatusCompleted) {
			terminalRows++
		}
	}
	if terminalRows != 1 {
		t.Errorf("completion rows=%d want one: %+v", terminalRows, after)
	}
}

// The projection can satisfy a projected status before the runner replays the
// workflow edge that produced it: an independent design attestation advances
// needs_design -> design_ready -> ready_for_implementation before the runner
// reports the design_ready entry. Replaying such an already-satisfied edge must
// record the traversal against the unchanged current status, never attempt an
// illegal backward status transition.
func TestWorkflowStateAlreadySatisfiedEdgeRecordsUnchangedHistory(t *testing.T) {
	cases := []struct {
		name        string
		from, state string
	}{
		{name: "design_ready_replayed_after_attestation", from: "needs_design", state: "design_ready"},
		{name: "needs_design_entered_late", from: "design_ready", state: "needs_design"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, store := newPluginTestTaskService(t)
			project := createProjectForPluginTasks(t, store)
			ctx := context.Background()
			row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "late edge"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
				t.Fatal(err)
			}
			svc := NewTaskService(DepsFromFullStore(store),
				WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")),
				WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")),
				WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }))
			if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", "needs_design"); err != nil {
				t.Fatal(err)
			}
			if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "needs_design", "design_ready"); err != nil {
				t.Fatal(err)
			}
			if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "design_ready", "ready_for_implementation"); err != nil {
				t.Fatal(err)
			}
			// Replay the edge whose projected status is already current.
			if err := svc.EnterWorkflowState(ctx, row.ID, "owner", tc.from, tc.state); err != nil {
				t.Fatalf("enter %s from %s: %v", tc.state, tc.from, err)
			}
			got, err := store.GetTask(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != model.TaskStatusReadyForImplementation {
				t.Errorf("replayed edge changed status to %s, want %s", got.Status, model.TaskStatusReadyForImplementation)
			}
			history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: row.ID, Descending: true})
			if err != nil {
				t.Fatal(err)
			}
			wantReason := "workflow entered " + tc.state + " from " + tc.from
			found := 0
			for _, h := range history {
				if h.Reason != wantReason || h.FromStatus != string(model.TaskStatusReadyForImplementation) || h.ToStatus != string(model.TaskStatusReadyForImplementation) {
					continue
				}
				found++
			}
			if found != 1 {
				t.Fatalf("traversal history %q from/to %s count=%d want one: %+v", wantReason, model.TaskStatusReadyForImplementation, found, history)
			}
		})
	}
}

func TestLogProgress_OwnedDesignStagesAndRefusals(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusClaimed, model.TaskStatusInProgress, model.TaskStatusNeedsDesign, model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation, model.TaskStatusTodo, model.TaskStatusCompleted, model.TaskStatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			project := createProjectForPluginTasks(t, store)
			ctx := context.Background()
			row, err := svc.Create(ctx, model.CreateTask{ProjectID: project, Title: "progress matrix"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Claim(ctx, row.ID, "owner"); err != nil {
				t.Fatal(err)
			}
			switch status {
			case model.TaskStatusCompleted:
				enterCheckedWorkForTest(t, svc, row.ID)
				_, err = svc.Complete(ctx, row.ID, "owner", "fixture")
			case model.TaskStatusReadyForImplementation:
				_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Reason: "fixture"})
				if err == nil {
					_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: model.TaskStatusDesignReady, Reason: "fixture"})
				}
				if err == nil {
					_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: status, Reason: "fixture"})
				}
			case model.TaskStatusDesignReady:
				_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Reason: "fixture"})
				if err == nil {
					_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: status, Reason: "fixture"})
				}
			default:
				_, err = svc.TransitionTask(ctx, row.ID, TaskTransitionCommand{Status: status, Reason: "fixture"})
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := svc.Get(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = svc.LogProgress(ctx, row.ID, "owner", 20, "observed")
			if workflowProgressStatus(status) {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("invalid stage logged: %v", err)
			}
			after, err := svc.Get(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Error("progress mutated lifecycle snapshot")
			}
			if workflowProgressStatus(status) {
				if _, err := svc.LogProgress(ctx, row.ID, "wrong", 10, ""); !errors.Is(err, model.ErrForbidden) {
					t.Errorf("wrong owner admitted: %v", err)
				}
			}
		})
	}
}

type workflowSnapshotStore struct {
	*pluginsqlite.SQLiteStore
	reads int
	race  bool
}

func (s *workflowSnapshotStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	s.reads++
	row, err := s.SQLiteStore.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.race && s.reads == 2 {
		row.UpdatedAt = row.UpdatedAt.Add(time.Second)
	}
	return row, nil
}
func TestWorkflowStateSnapshotRefusesBeforeEvaluation(t *testing.T) {
	base, store := newPluginTestTaskService(t)
	ctx := context.Background()
	project := createProjectForPluginTasks(t, store)
	row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	wrapped := &workflowSnapshotStore{SQLiteStore: store, race: true}
	checks := 0
	svc := NewTaskService(DepsFromFullStore(wrapped), WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { checks++; return nil }))
	err = svc.EnterWorkflowState(ctx, row.ID, "owner", "", "in_progress")
	if !errors.Is(err, model.ErrConflict) || checks != 0 {
		t.Fatalf("snapshot changed but entry evaluated: %v checks=%d", err, checks)
	}
	after, err := base.Get(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusClaimed {
		t.Fatal("snapshot race wrote a transition")
	}
}

func TestWorkflowStateEntry_CustomActionUsesStorageLifecycle(t *testing.T) {
	for _, action := range []string{"execute", "implement"} {
		t.Run(action, func(t *testing.T) {
			base, store := newPluginTestTaskService(t)
			ctx := context.Background()
			project := createProjectForPluginTasks(t, store)
			row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "custom workflow projection"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
				t.Fatal(err)
			}
			def := &process.ProcessDefinition{
				Name: "availability", Initial: "working",
				States: map[string]process.State{
					"working": {Name: "working", ExecutorAction: action},
					"checked": {Name: "checked", Terminal: true, TerminalKind: process.TerminalKindSuccess},
				},
				Transitions: map[string][]string{"working": {"checked"}},
			}
			checks := 0
			svc := NewTaskService(DepsFromFullStore(store),
				WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")),
				WithWorkflowStateDefinitions(fakePrerequisiteProcessDefinitionLookup{definition: def}),
				WithPreconditionEvaluator(func(_ context.Context, _ *model.Task, from, to model.TaskStatus) error {
					checks++
					if from != model.TaskStatusClaimed || to != model.TaskStatusInProgress {
						t.Errorf("guard evaluated %s -> %s, want claimed -> in_progress", from, to)
					}
					return nil
				}))
			for _, state := range []string{"working", "working", "checked"} {
				if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", state); err != nil {
					t.Fatalf("custom work must use the storage lifecycle without declaring storage states: %v", err)
				}
				after, err := base.Get(ctx, row.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.Status != model.TaskStatusInProgress || after.ClaimedBy != "owner" {
					t.Fatalf("entry %s: status=%s owner=%q, want owned in_progress", state, after.Status, after.ClaimedBy)
				}
			}
			if checks != 1 {
				t.Fatalf("custom work evaluated guarded edge %d times, want once", checks)
			}
			history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: row.ID})
			if err != nil {
				t.Fatal(err)
			}
			if len(history) != 2 {
				t.Fatalf("want claim and one work transition, got %v", history)
			}
			progress, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: row.ID})
			if err != nil {
				t.Fatal(err)
			}
			if len(progress) != 3 || !strings.Contains(progress[2].Notes, `"state":"checked"`) {
				t.Fatalf("custom workflow observations missing: %+v", progress)
			}
			done, err := svc.Complete(ctx, row.ID, "owner", "custom work completed")
			if err != nil {
				t.Fatal(err)
			}
			if done.Status != model.TaskStatusCompleted || done.ClaimedBy != "" {
				t.Fatalf("ordinary completion did not finish and release the task: %+v", done)
			}
		})
	}
}

func TestWorkflowStateMapping_CustomActionsAndTerminalRoles(t *testing.T) {
	for _, action := range []string{"execute", "transform", "run", "ingest", "implement", "other"} {
		t.Run(action, func(t *testing.T) {
			def := &process.ProcessDefinition{States: map[string]process.State{
				"first":           {Name: "first", ExecutorAction: action},
				"second":          {Name: "second", ExecutorAction: action},
				"queue":           {Name: "queue", ClaimTarget: "done"},
				"done":            {Name: "done", Terminal: true, TerminalKind: process.TerminalKindSuccess},
				"terminal_action": {Name: "terminal_action", Terminal: true, TerminalKind: process.TerminalKindSuccess, ExecutorAction: action},
			}}
			got, err := workflowStateIntents(def)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]model.TaskStatus{"first": model.TaskStatusInProgress, "second": model.TaskStatusInProgress}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("custom work/terminal projection=%v want %v", got, want)
			}
		})
	}
}

func TestWorkflowStateEntry_UsesConfiguredStorageLegality(t *testing.T) {
	base, store := newPluginTestTaskService(t)
	ctx := context.Background()
	project := createProjectForPluginTasks(t, store)
	row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "storage lifecycle refusal"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := base.Claim(ctx, row.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	def := &process.ProcessDefinition{States: map[string]process.State{"working": {Name: "working", ExecutorAction: "execute"}}}
	// This explicitly configured storage lifecycle denies claimed -> in_progress.
	storageLifecycle := process.NewStateMachine(&process.ProcessDefinition{
		States: map[string]process.State{"claimed": {Name: "claimed"}, "in_progress": {Name: "in_progress"}},
	})
	checks := 0
	svc := NewTaskService(DepsFromFullStore(store),
		WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithStateMachine(storageLifecycle),
		WithWorkflowStateDefinitions(fakePrerequisiteProcessDefinitionLookup{definition: def}),
		WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { checks++; return nil }))
	err = svc.EnterWorkflowState(ctx, row.ID, "owner", "", "working")
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), `cannot transition from "claimed" to "in_progress"`) {
		t.Fatalf("configured storage lifecycle must refuse the work edge: %v", err)
	}
	if checks != 0 {
		t.Fatalf("illegal storage edge evaluated preconditions %d times", checks)
	}
	after, err := base.Get(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("refused storage edge mutated lifecycle")
	}
	progress, err := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: row.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(progress) != 0 {
		t.Fatal("refused storage edge wrote an acknowledgment receipt")
	}
}

func TestWorkflowStateEntry_CustomWorkContinuesThroughClaimCursor(t *testing.T) {
	def, err := process.ParseAndValidate(fixture.DeliveryProcessYAML, "custom delivery fixture")
	if err != nil {
		t.Fatal(err)
	}
	base, store := newPluginTestTaskService(t)
	ctx := context.Background()
	project := createProjectForPluginTasks(t, store)
	row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "multiple custom work stages"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	checks := 0
	svc := NewTaskService(DepsFromFullStore(store),
		WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")),
		WithWorkflowStateDefinitions(fakePrerequisiteProcessDefinitionLookup{definition: def}),
		WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { checks++; return nil }))
	for _, state := range []string{"needs_draft", "draft_ready", "ready_for_assembly", "claimed", "assembling", "checked"} {
		if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", state); err != nil {
			t.Fatalf("custom work continuation through %q must retain in_progress: %v", state, err)
		}
		after, err := base.Get(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Status != model.TaskStatusInProgress || after.ClaimedBy != "owner" {
			t.Fatalf("custom continuation rewound storage: %+v", after)
		}
	}
	if checks != 1 {
		t.Fatalf("custom continuation evaluated work entry %d times, want once", checks)
	}
}

// A custom definition may declare a nonterminal design state with no gate
// binding anywhere after it. Entering that state must succeed even though the
// definition derives no design_ready/ready_for_implementation role: the design
// state keeps its design role instead.
//
// KNOWN GAP, not success: leaving needs_design for work still requires the
// normal design path (design_ready -> ready_for_implementation -> claimed), so
// the work edge below is refused. Whether an ungated design state may exit
// straight to work is an open design-clear policy question.
func TestWorkflowStateEntry_UngatedCustomDesignStateEntryAdmitted(t *testing.T) {
	base, store := newPluginTestTaskService(t)
	ctx := context.Background()
	project := createProjectForPluginTasks(t, store)
	row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "ungated custom design"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	def := &process.ProcessDefinition{Name: "ungated-design", Initial: "designing",
		States: map[string]process.State{
			"designing": {Name: "designing", ExecutorAction: "design"},
			"working":   {Name: "working", ExecutorAction: "execute"},
			"checked":   {Name: "checked", Terminal: true, TerminalKind: process.TerminalKindSuccess},
		},
		Transitions: map[string][]string{"designing": {"working"}, "working": {"checked"}},
	}
	svc := NewTaskService(DepsFromFullStore(store),
		WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")),
		WithWorkflowStateDefinitions(fakePrerequisiteProcessDefinitionLookup{definition: def}),
		WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }))
	if err := svc.EnterWorkflowState(ctx, row.ID, "owner", "", "designing"); err != nil {
		t.Fatalf("entry into an ungated custom design state must succeed: %v", err)
	}
	after, err := base.Get(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusNeedsDesign || after.ClaimedBy != "owner" {
		t.Fatalf("design entry: status=%s owner=%q, want owned needs_design", after.Status, after.ClaimedBy)
	}
	// Known gap: an ungated design state keeps its design role, so the storage
	// path out of needs_design is still the normal one. The work edge is out of
	// order today and the task must stay put.
	err = svc.EnterWorkflowState(ctx, row.ID, "owner", "designing", "working")
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("work entry after an ungated design state must be refused as out of order, got %v", err)
	}
	if !strings.Contains(err.Error(), "out of order") {
		t.Fatalf("work entry refusal must name the ordering problem, got %v", err)
	}
	after, err = base.Get(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusNeedsDesign || after.ClaimedBy != "owner" {
		t.Fatalf("refused work entry mutated storage: status=%s owner=%q, want owned needs_design", after.Status, after.ClaimedBy)
	}
}

type receiptSnapshotStore struct {
	storage.Store
	changeOwner bool
}

func (s receiptSnapshotStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error { return fn(receiptSnapshotStore{Store: tx, changeOwner: s.changeOwner}) })
}
func (s receiptSnapshotStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.Store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.changeOwner {
		row.ClaimedBy = "foreign-owner"
	} else {
		row.UpdatedAt = row.UpdatedAt.Add(time.Second)
	}
	return row, nil
}
func TestWorkflowStateReceiptClassifiesConcurrentOwnerChange(t *testing.T) {
	for _, owner := range []bool{false, true} {
		t.Run(map[bool]string{false: "snapshot", true: "owner"}[owner], func(t *testing.T) {
			base, store := newPluginTestTaskService(t)
			project := createProjectForPluginTasks(t, store)
			ctx := context.Background()
			row, err := base.Create(ctx, model.CreateTask{ProjectID: project, Title: "receipt race"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := base.Claim(ctx, row.ID, "owner"); err != nil {
				t.Fatal(err)
			}
			deps := DepsFromFullStore(store)
			deps.Audit.Progress = receiptSnapshotStore{Store: store, changeOwner: owner}
			svc := NewTaskService(deps, WithWorkflowStateDefinitions(NewWorkflowProcessDefinitionLookup(store, "")), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }))
			err = svc.EnterWorkflowState(ctx, row.ID, "owner", "", "verified")
			var mismatch *TaskOwnerMismatch
			if owner {
				if !errors.As(err, &mismatch) || mismatch.TaskID != row.ID || !errors.Is(err, model.ErrForbidden) {
					t.Fatalf("receipt owner change lost ownership classification: %v", err)
				}
			} else if !errors.Is(err, model.ErrConflict) {
				t.Fatalf("ordinary snapshot change misclassified: %v", err)
			}
			rows, listErr := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: row.ID})
			if listErr != nil || len(rows) != 0 {
				t.Fatal("refused receipt wrote progress")
			}
		})
	}
}
