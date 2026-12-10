package executor

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestProviderAdmissionKeyBinding(t *testing.T) {
	field, ok := reflect.TypeFor[RunBinding]().FieldByName("ProviderAdmissionKey")
	if !ok {
		t.Fatal("RunBinding does not carry the provider admission key")
	}
	if field.Tag.Get("json") != "provider_admission_key,omitempty" {
		t.Fatal("optional binding wire field changed")
	}
	if _, ok = reflect.TypeFor[RunAdmission]().FieldByName("ProviderAdmissionKey"); ok {
		t.Fatal("frozen admission shape changed")
	}
	r := RunBinding{RunID: "run-fixture", Attempt: 1, DispatchedAt: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC), Placement: "pool", Lease: LeaseRef{Token: "token-fixture", Generation: "grant-fixture"}}
	if err := r.Validate(); err != nil {
		t.Fatal("legacy binding now requires a key", err)
	}
	reflect.ValueOf(&r).Elem().FieldByName("ProviderAdmissionKey").SetString("opaque-provider-key")
	copy := r
	reflect.ValueOf(&copy).Elem().FieldByName("ProviderAdmissionKey").SetString("different-key")
	if r.Equal(copy) {
		t.Fatal("binding equality ignores provider admission key")
	}
	raw, err := json.Marshal(RunAdmission{RunID: r.RunID, DispatchedAt: r.DispatchedAt, Placement: r.Placement})
	if err != nil {
		t.Fatal(err)
	}
	const original = `{"run_id":"run-fixture","dispatched_at":"2026-10-29T00:00:00Z","placement":"pool"}`
	if string(raw) != original {
		t.Fatalf("admission bytes changed: %s", raw)
	}
}

func TestProviderAdmissionKeySelectionRequirement(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		err := RequireProviderAdmissionKey(RunBinding{Placement: placement})
		var missing *MissingProviderAdmissionKeyError
		if (placement == "pool") != errors.As(err, &missing) {
			t.Fatalf("selection requirement for %s: %v", placement, err)
		}
	}
	if err := RequireProviderAdmissionKey(RunBinding{Placement: "pool", ProviderAdmissionKey: "opaque-provider-key"}); err != nil {
		t.Fatal(err)
	}
}
