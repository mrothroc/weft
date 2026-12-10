package dispatch_test

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// Reflect on the public method so this reproduction compiles before the new
// DispatchInput type exists. This pins the reviewed entry point, not a stub.
func TestUnifiedDispatchPlacementBaseline(t *testing.T) {
	method, ok := reflect.TypeOf((*dispatch.Service)(nil)).MethodByName("Dispatch")
	if !ok {
		t.Fatal("Service.Dispatch is absent: no unified placement=adhoc use case")
	}
	if method.Type.NumIn() != 3 || method.Type.NumOut() != 2 {
		t.Fatalf("Dispatch must accept context/input and return outcome/error: %s", method.Type)
	}
	input := method.Type.In(2)
	if input.Kind() == reflect.Pointer {
		input = input.Elem()
	}
	if input.Kind() != reflect.Struct {
		t.Fatalf("Dispatch input must be a struct with placement: %s", input)
	}
	field, ok := input.FieldByName("Placement")
	if !ok || field.Type.Kind() != reflect.String {
		t.Fatal("Dispatch input lacks string Placement for the unified use case")
	}
}

func TestAdhocAdmissionAuthorityBaseline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	journal := admissionstore.New(path)
	candidate := admissionstore.Candidate{
		Scope: "fixture-host", Kind: "enqueue", Key: "fixture-key", Digest: "fixture-digest",
		FrozenRequest: []byte(`{"placement":"adhoc","prompt":"inspect fixture"}`),
	}
	// Set the future field if present, without an uncompilable future-type use.
	if placement := reflect.ValueOf(&candidate).Elem().FieldByName("Placement"); placement.IsValid() && placement.CanSet() && placement.Kind() == reflect.String {
		placement.SetString("adhoc")
	}
	record, _, err := journal.Resolve(t.Context(), candidate, func() string { return "fixture-run" })
	if err != nil {
		t.Fatal(err)
	}
	if record.Run.Placement != "adhoc" {
		t.Errorf("admitted adhoc request recorded placement=%q; want adhoc", record.Run.Placement)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, table := range []string{"adhoc_run_epochs", "adhoc_grants", "adhoc_task_bindings", "adhoc_operations", "adhoc_execution_drains"} {
		var count int
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("host daemon.db authority table %s absent after adhoc admission", table)
		}
	}
}
