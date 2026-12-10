package executor

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRunBindingValidation(t *testing.T) {
	valid := RunBinding{RunID: "opaque-run", Attempt: 1, Placement: "pool", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Lease: LeaseRef{Token: "private-bearer", Generation: "opaque-not-a-counter"}}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*RunBinding){
		"missing run":        func(r *RunBinding) { r.RunID = " " },
		"zero attempt":       func(r *RunBinding) { r.Attempt = 0 },
		"zero dispatch":      func(r *RunBinding) { r.DispatchedAt = time.Time{} },
		"non UTC":            func(r *RunBinding) { r.DispatchedAt = r.DispatchedAt.In(time.FixedZone("elsewhere", 3600)) },
		"empty placement":    func(r *RunBinding) { r.Placement = "" },
		"missing token":      func(r *RunBinding) { r.Lease.Token = "" },
		"missing generation": func(r *RunBinding) { r.Lease.Generation = "" },
		"self predecessor":   func(r *RunBinding) { r.PredecessorRunID = r.RunID },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := valid
			mutate(&r)
			err := r.Validate()
			if !errors.Is(err, ErrInvalidRunBinding) {
				t.Fatalf("expected structural refusal, got %v", err)
			}
			if strings.Contains(err.Error(), valid.Lease.Token) {
				t.Fatal("validation disclosed bearer token")
			}
		})
	}
	if err := (RunBinding{}).Validate(); !errors.Is(err, ErrInvalidRunBinding) {
		t.Fatalf("zero binding err=%v", err)
	}
	lease := TaskLease{LeaseToken: valid.Lease.Token, LeaseGeneration: valid.Lease.Generation, Run: valid}
	if err := ValidateRunBindingForLease(lease); err != nil {
		t.Fatal(err)
	}
	lease.LeaseGeneration = "other-opaque-grant"
	if err := ValidateRunBindingForLease(lease); !errors.Is(err, ErrInvalidRunBinding) || strings.Contains(err.Error(), valid.Lease.Token) {
		t.Fatalf("mismatched reference refusal=%v", err)
	}
}
func TestRunAdmissionPreparationHasNoGrant(t *testing.T) {
	admission := RunAdmission{RunID: "run", Placement: "future-neutral-placement"}
	if err := admission.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (RunAdmission{}).Validate(); !errors.Is(err, ErrInvalidRunBinding) {
		t.Fatalf("zero admission err=%v", err)
	}
	admission.DispatchedAt = time.Now().UTC()
	if err := admission.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRunStateContextEqualComparesRunByIdentity(t *testing.T) {
	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	base := RunStateContext{ScopeID: "scope", Subject: RunStateSubject{Owner: "owner", Store: "store", TaskRef: "task"}, AuthorRef: "author", Workflow: RunStateWorkflow{Name: "wf", Version: "1", SHA256: "digest"}, ExecutionID: "execution", Run: RunBinding{RunID: "run", Attempt: 1, Placement: "pool", DispatchedAt: at, Lease: LeaseRef{Token: "token", Generation: "generation"}}, SessionDirectory: "/sessions"}
	same := base
	// The same instant in another Location is the same run; struct == says otherwise.
	same.Run.DispatchedAt = at.In(time.FixedZone("elsewhere", 3600))
	if !base.Equal(same) {
		t.Fatal("same run identity at the same instant compared unequal")
	}
	cases := map[string]func(*RunStateContext){
		"scope":             func(c *RunStateContext) { c.ScopeID = "other" },
		"subject owner":     func(c *RunStateContext) { c.Subject.Owner = "other" },
		"subject store":     func(c *RunStateContext) { c.Subject.Store = "other" },
		"subject task":      func(c *RunStateContext) { c.Subject.TaskRef = "other" },
		"author":            func(c *RunStateContext) { c.AuthorRef = "other" },
		"workflow name":     func(c *RunStateContext) { c.Workflow.Name = "other" },
		"workflow version":  func(c *RunStateContext) { c.Workflow.Version = "2" },
		"workflow digest":   func(c *RunStateContext) { c.Workflow.SHA256 = "other" },
		"execution":         func(c *RunStateContext) { c.ExecutionID = "other" },
		"run attempt":       func(c *RunStateContext) { c.Run.Attempt = 2 },
		"run instant":       func(c *RunStateContext) { c.Run.DispatchedAt = at.Add(time.Nanosecond) },
		"lease generation":  func(c *RunStateContext) { c.Run.Lease.Generation = "other" },
		"session directory": func(c *RunStateContext) { c.SessionDirectory = "/elsewhere" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			other := base
			mutate(&other)
			if base.Equal(other) || other.Equal(base) {
				t.Fatalf("contexts differing in %s compared equal", name)
			}
		})
	}
}
