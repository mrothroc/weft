package procidentity

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

// A scope whose leader is not a real process identity must fail closed rather
// than seed the expansion with pid 0 and adopt the whole system.
func TestReviewCensusScopeRejectsNonPositiveLeader(t *testing.T) {
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 0, Group: 0}})
	rows := []execproc.ProcessIdentity{{PID: 1, ParentPID: 0, Group: 1}, {PID: 0, ParentPID: 0, Group: 0}}
	got, err := censusDescendantScope(ctx, rows)
	if !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("non-positive leader not refused: %v", err)
	}
	scope, _ := execproc.CensusScopeFromContext(got)
	for _, owned := range scope.Owned {
		if owned.PID == 1 {
			t.Fatal("non-positive leader adopted pid 1 as owned")
		}
	}
}

// An Owned entry with a non-positive pid is equally never a real process.
func TestReviewCensusScopeRejectsNonPositiveOwned(t *testing.T) {
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 5, Group: 5}, Owned: []execproc.ProcessIdentity{{PID: 0}}})
	rows := []execproc.ProcessIdentity{{PID: 1, ParentPID: 0, Group: 1}}
	got, err := censusDescendantScope(ctx, rows)
	if !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("non-positive owned entry not refused: %v", err)
	}
	scope, _ := execproc.CensusScopeFromContext(got)
	for _, owned := range scope.Owned {
		if owned.PID == 1 {
			t.Fatal("non-positive owned entry adopted pid 1 as owned")
		}
	}
}

// scopedGroupVisibility must refuse an invalid scope instead of silently
// skipping the kernel group check.
func TestReviewScopedGroupVisibilityRejectsInvalidScope(t *testing.T) {
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 5, Group: 0}})
	if err := scopedGroupVisibility(ctx, nil, func(int) error { return nil }); !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("invalid scope silently admitted drain: %v", err)
	}
	if err := scopedGroupVisibility(t.Context(), nil, func(int) error { return nil }); err != nil {
		t.Fatalf("absent scope refused: %v", err)
	}
	valid := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 5, Group: 5}})
	if err := scopedGroupVisibility(valid, []execproc.ProcessIdentity{{PID: 6, Group: 5}}, func(int) error { return nil }); err != nil {
		t.Fatalf("visible live group refused: %v", err)
	}
}

// A missing existence probe is not proof that the group is gone.
func TestReviewScopedGroupVisibilityNilExists(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("nil existence probe panicked: %v", recovered)
		}
	}()
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 5, Group: 5}})
	err := scopedGroupVisibility(ctx, nil, nil)
	if !errors.Is(err, ErrProcessUnverifiable) {
		t.Fatalf("missing existence probe admitted drain: %v", err)
	}
}
