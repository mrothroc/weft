package model

import (
	"testing"
)

// TestPluginTaskLifecycleGenerated_HasAllCanonicalStates pins the plugin
// generated task status set against the canonical YAML. An earlier audit
// found the plugin was missing `verified`, `reviewing`,
// `waiting_for_human`; a later change wired the generator and
// this test stops the regression from recurring.
func TestPluginTaskLifecycleGenerated_HasAllCanonicalStates(t *testing.T) {
	must := []string{
		"todo", "claimed", "needs_design", "design_ready",
		"ready_for_implementation", "in_progress", "verified", "reviewing",
		"waiting_for_human", "escalated", "blocked", "completed", "cancelled",
	}
	got := TaskStatuses()
	if len(got) != len(must) {
		t.Fatalf("TaskStatuses() length = %d, want %d (got=%v)", len(got), len(must), got)
	}
	have := make(map[string]struct{}, len(got))
	for _, s := range got {
		have[s] = struct{}{}
	}
	for _, want := range must {
		if _, ok := have[want]; !ok {
			t.Errorf("TaskStatuses() missing canonical status %q", want)
		}
		if !IsTaskStatus(want) {
			t.Errorf("IsTaskStatus(%q) = false, want true", want)
		}
	}
}

// TestPluginTaskLifecycleGenerated_StringValuesMatchHost — RETIRED after a
// prior refactor removed the host/plugin model split.
//
// This test was the original cross-package YAML-drift guard between host and
// plugin Task lifecycle definitions. After that refactor, the host's
// internal/model package re-exports plugin types via type aliases
// (internal/model/task.go → plugins/weft-local/model → this internal
// package), so host's `TaskStatuses()` IS this package's
// `TaskStatusesTyped()` at the type-system level — there is no second
// generator output to drift against. The drift the test was guarding has
// been removed by construction.
//
// Re-introducing the test as-written would create an import cycle
// (host's internal/model now reaches back into this package via the
// public proxy). The canonical state set is still pinned by
// TestPluginTaskLifecycleGenerated_HasAllCanonicalStates above.

// TestModel_TaskStatusAliasesPointToGeneratedConstants — RETIRED.
//
// This test pinned the hand-written StatusXxx aliases to the generated
// TaskStatusXxx constants while both existed. The aliases were deleted once
// every call site migrated to the generated names, so there is nothing left
// to drift. The canonical string values remain pinned by
// TestTaskStatusValues (task_test.go) and
// TestPluginTaskLifecycleGenerated_HasAllCanonicalStates above.
