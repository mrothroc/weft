package sqlite

import (
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// fakeResult is a fake sql.Result whose RowsAffected behavior is fully
// controlled by the test table. LastInsertId is never consulted by
// requireRowsAffected.
type fakeResult struct {
	rows    int64
	rowsErr error
}

func (f fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (f fakeResult) RowsAffected() (int64, error) { return f.rows, f.rowsErr }

func TestRequireRowsAffected(t *testing.T) {
	driverErr := errors.New("driver exploded")
	zeroConflict := fmt.Errorf("project p1: %w", model.ErrConflict)
	zeroNotFound := fmt.Errorf("project p1: %w", model.ErrNotFound)

	tests := []struct {
		name       string
		result     fakeResult
		errContext string
		zeroErr    error
		wantErr    error  // sentinel the returned error must satisfy errors.Is for; nil means no error
		wantMsg    string // exact message of the returned error; empty means no error
	}{
		{
			name:    "one row affected returns nil",
			result:  fakeResult{rows: 1},
			zeroErr: zeroConflict,
		},
		{
			name:    "many rows affected returns nil",
			result:  fakeResult{rows: 7},
			zeroErr: zeroConflict,
		},
		{
			name:    "zero rows returns zeroErr unchanged (OCC conflict)",
			result:  fakeResult{rows: 0},
			zeroErr: zeroConflict,
			wantErr: model.ErrConflict,
			wantMsg: "project p1: " + model.ErrConflict.Error(),
		},
		{
			name:    "zero rows returns zeroErr unchanged (delete not-found)",
			result:  fakeResult{rows: 0},
			zeroErr: zeroNotFound,
			wantErr: model.ErrNotFound,
			wantMsg: "project p1: " + model.ErrNotFound.Error(),
		},
		{
			name:    "zero rows returns bare sentinel zeroErr unchanged",
			result:  fakeResult{rows: 0},
			zeroErr: model.ErrNotFound,
			wantErr: model.ErrNotFound,
			wantMsg: model.ErrNotFound.Error(),
		},
		{
			name:       "RowsAffected error is wrapped with errContext",
			result:     fakeResult{rowsErr: driverErr},
			errContext: "checking rows affected for project p1",
			zeroErr:    zeroConflict,
			wantErr:    driverErr,
			wantMsg:    "checking rows affected for project p1: driver exploded",
		},
		{
			name:       "RowsAffected error wins even when rows is zero",
			result:     fakeResult{rows: 0, rowsErr: driverErr},
			errContext: "checking rows affected for project p1",
			zeroErr:    zeroConflict,
			wantErr:    driverErr,
			wantMsg:    "checking rows affected for project p1: driver exploded",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := requireRowsAffected(tt.result, tt.errContext, tt.zeroErr)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("requireRowsAffected() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("requireRowsAffected() = nil, want error satisfying %v", tt.wantErr)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("errors.Is(%v, %v) = false, want true", err, tt.wantErr)
			}
			if err.Error() != tt.wantMsg {
				t.Errorf("error message = %q, want %q", err.Error(), tt.wantMsg)
			}
		})
	}
}

// TestRequireRowsAffectedZeroErrIdentity pins that the zero-rows path returns
// the caller's zeroErr value itself (not a wrapped copy), so call sites keep
// full control of sentinel identity and message text.
func TestRequireRowsAffectedZeroErrIdentity(t *testing.T) {
	zeroErr := fmt.Errorf("task t1: %w", model.ErrConflict)
	err := requireRowsAffected(fakeResult{rows: 0}, "unused", zeroErr)
	if err != zeroErr {
		t.Fatalf("zero-rows path returned %#v, want the identical zeroErr value", err)
	}
}
