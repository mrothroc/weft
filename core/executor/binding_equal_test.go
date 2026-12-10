package executor

import (
	"encoding/json"
	"testing"
	"time"
)

func equalTestBinding(t *testing.T) (LeaseBinding, LeaseBinding) {
	t.Helper()
	lease := LeaseRef{Token: "grant", Generation: "generation"}
	original := LeaseBinding{Run: RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now(), Placement: "pool", PredecessorRunID: "prior", Lease: lease}, ExecutionID: "execution", TaskID: "subject", Lease: lease}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip LeaseBinding
	if err := json.Unmarshal(data, &roundtrip); err != nil {
		t.Fatal(err)
	}
	return original, roundtrip
}

func TestRunBindingEqual(t *testing.T) {
	original, roundtrip := equalTestBinding(t)
	relocated := original.Run
	relocated.DispatchedAt = original.Run.DispatchedAt.In(time.FixedZone("other", 3600))
	for name, equivalent := range map[string]RunBinding{"monotonic roundtrip": roundtrip.Run, "different location": relocated, "identity": original.Run} {
		t.Run(name, func(t *testing.T) {
			if !original.Run.Equal(equivalent) || !equivalent.Equal(original.Run) {
				t.Error("equivalent run bindings compared unequal")
			}
		})
	}
	for _, change := range runBindingFieldChanges() {
		t.Run(change.name, func(t *testing.T) {
			different := original.Run
			change.mutate(&different)
			if original.Run.Equal(different) || different.Equal(original.Run) {
				t.Error("different run binding field compared equal")
			}
		})
	}
	if !(RunBinding{}).Equal(RunBinding{}) {
		t.Error("zero run bindings compared unequal")
	}
}

type runBindingFieldChange struct {
	name   string
	mutate func(*RunBinding)
}

func runBindingFieldChanges() []runBindingFieldChange {
	return []runBindingFieldChange{
		{"ProviderAdmissionKey", func(r *RunBinding) { r.ProviderAdmissionKey += "other" }},
		{"RunID", func(r *RunBinding) { r.RunID += "other" }},
		{"Attempt", func(r *RunBinding) { r.Attempt++ }},
		{"DispatchedAt", func(r *RunBinding) { r.DispatchedAt = r.DispatchedAt.Add(time.Nanosecond) }},
		{"Placement", func(r *RunBinding) { r.Placement += "other" }},
		{"PredecessorRunID", func(r *RunBinding) { r.PredecessorRunID += "other" }},
		{"Lease.Token", func(r *RunBinding) { r.Lease.Token += "other" }},
		{"Lease.Generation", func(r *RunBinding) { r.Lease.Generation += "other" }},
	}
}
func TestLeaseBindingEqual(t *testing.T) {
	original, roundtrip := equalTestBinding(t)
	relocated := original
	relocated.Run.DispatchedAt = original.Run.DispatchedAt.In(time.FixedZone("other", 3600))
	for name, equivalent := range map[string]LeaseBinding{"monotonic roundtrip": roundtrip, "different location": relocated, "identity": original} {
		t.Run(name, func(t *testing.T) {
			if !original.Equal(equivalent) || !equivalent.Equal(original) {
				t.Error("equivalent lease bindings compared unequal")
			}
		})
	}
	changes := []struct {
		name   string
		mutate func(*LeaseBinding)
	}{
		{"ExecutionID", func(b *LeaseBinding) { b.ExecutionID += "other" }},
		{"TaskID", func(b *LeaseBinding) { b.TaskID += "other" }},
		{"Lease.Token", func(b *LeaseBinding) { b.Lease.Token += "other" }},
		{"Lease.Generation", func(b *LeaseBinding) { b.Lease.Generation += "other" }},
	}
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			different := original
			change.mutate(&different)
			if original.Equal(different) || different.Equal(original) {
				t.Error("different lease binding field compared equal")
			}
		})
	}
	for _, change := range runBindingFieldChanges() {
		t.Run("Run."+change.name, func(t *testing.T) {
			different := original
			change.mutate(&different.Run)
			if original.Equal(different) || different.Equal(original) {
				t.Error("different nested run field compared equal")
			}
		})
	}
	if !(LeaseBinding{}).Equal(LeaseBinding{}) {
		t.Error("zero lease bindings compared unequal")
	}
}

func TestLeaseBindingCanonical(t *testing.T) {
	original, roundtrip := equalTestBinding(t)
	relocated := original
	relocated.Run.DispatchedAt = original.Run.DispatchedAt.In(time.FixedZone("other", 3600))
	canonical := original.Canonical()
	for name, equivalent := range map[string]LeaseBinding{"roundtrip": roundtrip, "location": relocated, "original": original} {
		t.Run(name, func(t *testing.T) {
			other := equivalent.Canonical()
			if !canonical.Equal(other) || canonical.Run.DispatchedAt != other.Run.DispatchedAt {
				t.Error("canonical identities have unequal comparable representations")
			}
			if !equivalent.Equal(other) || other.Run.DispatchedAt.Location() != time.UTC || other.Run.DispatchedAt != other.Run.DispatchedAt.Round(0) {
				t.Error("canonicalization changed identity or retained location/monotonic data")
			}
			again := other.Canonical()
			if !again.Equal(other) || again.Run.DispatchedAt != other.Run.DispatchedAt {
				t.Error("canonicalization is not idempotent")
			}
		})
	}
	if !((LeaseBinding{}).Canonical()).Equal(LeaseBinding{}) {
		t.Error("canonicalization changed zero identity")
	}
}
