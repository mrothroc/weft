package executor

import (
	"reflect"
	"testing"
	"time"
)

// Reflection keeps the baseline buildable while the missing contract is red.
func TestPoolRunIdentityReproduction_LeaseCarriesResolvedBinding(t *testing.T) {
	field, ok := reflect.TypeOf(TaskLease{}).FieldByName("Run")
	if !ok {
		t.Fatal("TaskLease has no Run field: a pool lease cannot supply resolved run identity to the worker")
	}
	if field.Tag.Get("json") != "run_binding" || field.Type.Kind() != reflect.Struct {
		t.Fatalf("TaskLease.Run must be a value binding with json tag run_binding, got %v %q", field.Type, field.Tag.Get("json"))
	}
	want := map[string]reflect.Type{
		"RunID":            reflect.TypeOf(""),
		"Attempt":          reflect.TypeOf(uint64(0)),
		"DispatchedAt":     reflect.TypeOf(time.Time{}),
		"Placement":        reflect.TypeOf(""),
		"PredecessorRunID": reflect.TypeOf(""),
		"Lease":            reflect.TypeOf(LeaseRef{}),
	}
	for name, typ := range want {
		got, found := field.Type.FieldByName(name)
		if !found || got.Type != typ {
			t.Errorf("resolved run binding field %s: got %v (present=%v), want %v", name, got.Type, found, typ)
		}
	}
}
