// Package poolidentity supplies explicit independent admission facts to tests.
// It never repairs a production input or legacy row.
package poolidentity

import (
	"github.com/google/uuid"
	"time"
	"wefthq.dev/weft/core/executor"
)

func Key() string { return uuid.NewString() }
func Admission() executor.RunAdmission {
	return executor.RunAdmission{RunID: uuid.NewString(), Placement: "pool", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
}
func Binding(token, generation string) executor.RunBinding {
	a := Admission()
	return executor.RunBinding{RunID: a.RunID, Placement: a.Placement, DispatchedAt: a.DispatchedAt, Attempt: 1, Lease: executor.LeaseRef{Token: token, Generation: generation}}
}
