//go:build unix

package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// enrolledSource drives one legacy journal through the production opener to a
// completed enrollment, returning the opened store and its configuration.
func enrolledSource(t *testing.T) (*Store, Config) {
	t.Helper()
	_, cfg := ownerSource(t)
	opened, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := opened.Close(); err != nil {
			t.Error(err)
		}
	})
	return opened, cfg
}

// endContextAtCommit installs the commit seam: after the last classification
// query it ends the transaction's context and completes the rollback, so the
// next Commit deterministically observes sql.ErrTxDone. It restores the seam
// when the test finishes.
func endContextAtCommit(t *testing.T, cancel context.CancelCauseFunc, cause error) {
	t.Helper()
	enrollmentCommitProbe = func(tx *sql.Tx) {
		cancel(cause)
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("commit seam rollback: %v", err)
		}
	}
	t.Cleanup(func() { enrollmentCommitProbe = nil })
}

func TestEnrollmentEligibleCommitKeepsCancellationCause(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"deadline", context.DeadlineExceeded},
		{"explicit", errors.New("operator interrupt")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened, cfg := enrolledSource(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			endContextAtCommit(t, cancel, tc.cause)
			_, err := enrollmentEligible(ctx, cfg, opened.db)
			if !errors.Is(err, tc.cause) {
				t.Fatalf("read commit lost cancellation cause %v: got %v", tc.cause, err)
			}
			if !errors.Is(err, sql.ErrTxDone) {
				t.Fatalf("read commit did not retain sql.ErrTxDone: %v", err)
			}
		})
	}
}

func TestProvenanceMigrationCandidateCommitKeepsCancellationCause(t *testing.T) {
	_, cfg := enrolledSource(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("operator interrupt")
	endContextAtCommit(t, cancel, cause)
	candidate, err := provenanceMigrationCandidate(ctx, cfg)
	if candidate {
		t.Fatal("a completed enrollment was classified as a migration candidate")
	}
	if !errors.Is(err, cause) {
		t.Fatalf("provenance read commit lost cancellation cause %v: got %v", cause, err)
	}
}

func TestIssuerSnapshotHeldCommitKeepsCancellationCause(t *testing.T) {
	opened, _ := enrolledSource(t)
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("operator interrupt")
	endContextAtCommit(t, cancel, cause)
	_, _, err := (&ExistingIssuer{store: opened}).issuerSnapshotHeld(ctx, "provider", "", true)
	if !errors.Is(err, cause) {
		t.Fatalf("issuer snapshot read commit lost cancellation cause %v: got %v", cause, err)
	}
}

func TestCommitReadErrorLeavesLiveContextFailure(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		t.Fatal(err)
	}
	err = commitReadError(t.Context(), tx.Commit())
	if !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("live-context commit failure not retained: %v", err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("live-context commit failure was relabelled a cancellation: %v", err)
	}
}

func TestCommitReadErrorNilError(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("operator interrupt"))
	if err := commitReadError(ctx, nil); err != nil {
		t.Fatalf("nil commit error became %v", err)
	}
}

func TestCommitReadErrorKeepsEndedContextNonTxDoneError(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(context.DeadlineExceeded)
	failure := errors.New("disk full")
	if err := commitReadError(ctx, failure); err != failure {
		t.Fatalf("a non-ErrTxDone failure was relabelled: %v", err)
	}
}
