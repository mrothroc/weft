package model

import "testing"

// TestTaskStatusesTyped_ValuesMatchStringHelper is an earlier guard pinning
// that the typed-slice helper returns the same set, in the same order, as the
// generator-emitted string helper. The typed helper exists so a host bridge
// can re-export it under the host's existing model.TaskStatuses() []TaskStatus
// name without reshaping the generator output. If a future change drifts the
// two helpers (different order, different membership) this test surfaces the
// regression.
func TestTaskStatusesTyped_ValuesMatchStringHelper(t *testing.T) {
	stringForm := TaskStatuses()
	typedForm := TaskStatusesTyped()

	if len(stringForm) != len(typedForm) {
		t.Fatalf("len(TaskStatuses())=%d, len(TaskStatusesTyped())=%d", len(stringForm), len(typedForm))
	}
	for i := range stringForm {
		if string(typedForm[i]) != stringForm[i] {
			t.Errorf("TaskStatusesTyped()[%d]=%q, TaskStatuses()[%d]=%q",
				i, string(typedForm[i]), i, stringForm[i])
		}
	}
}

// TestTaskStatusesTyped_ReturnsCopy guards against any future implementation
// that hands back a shared backing array. The contract (mirroring the string
// helper) is "caller may mutate freely without affecting subsequent calls".
func TestTaskStatusesTyped_ReturnsCopy(t *testing.T) {
	first := TaskStatusesTyped()
	if len(first) == 0 {
		t.Fatal("TaskStatusesTyped() returned empty slice")
	}
	first[0] = TaskStatus("mutated")
	second := TaskStatusesTyped()
	if string(second[0]) == "mutated" {
		t.Errorf("TaskStatusesTyped() shares backing array between calls: second[0]=%q", second[0])
	}
}
