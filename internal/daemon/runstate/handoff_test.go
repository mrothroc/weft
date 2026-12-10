package runstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

type rangeSealer interface {
	SealRange(context.Context, *sql.Conn, string, string, executor.WorkspaceResultRef, adhoclease.Receipt) error
}

func TestRangeHandoffSealRequiresClosedVisitsAndSubject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	c := testContext()
	path := filepath.Join(t.TempDir(), "daemon.db")
	s := New(path)
	w := testWriter(t, s, c)
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
	sealer, ok := any(w).(rangeSealer)
	if !ok {
		t.Fatal("run-state range sealer unavailable")
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, ExecutionID: c.ExecutionID, TaskID: c.Subject.TaskRef})
	receipt := adhoclease.Receipt{Version: 1, OperationID: "terminal", RunID: c.Run.RunID, Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, Kind: "complete", Digest: "digest"}
	result := executor.WorkspaceResultRef{RepositoryCommonDir: "repository", Branch: "retained", BaseCommit: "base", HeadCommit: "head"}
	seal := func(ctx context.Context, writer rangeSealer) error {
		db, err := s.open(ctx, false)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		return immediate(ctx, db, func(conn *sql.Conn) error { return writer.SealRange(ctx, conn, "alpha", "beta", result, receipt) })
	}
	if err := seal(ctx, sealer); !errors.Is(err, ErrConflict) {
		t.Fatalf("in-flight seal=%v", err)
	}
	apply(t, w, 2, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: executor.RunStateArtifact{Reference: "inline", Digest: "output"}})
	foreign := c
	foreign.Subject.TaskRef = "foreign"
	other := testWriter(t, s, foreign)
	if err := seal(ctx, any(other).(rangeSealer)); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatalf("foreign seal=%v", err)
	}
	if err := seal(ctx, sealer); err != nil {
		t.Fatal(err)
	}
	if err := seal(ctx, sealer); !errors.Is(err, ErrConflict) {
		t.Fatalf("second seal=%v", err)
	}
	reopened, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	var raw []byte
	if err = reopened.QueryRow(`SELECT handoff_json FROM run_states WHERE run_id=?`, c.Run.RunID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var h struct {
		Entry, End, Phase string
		Revision          uint64
		Terminal          adhoclease.Receipt
		StateDigest       string
	}
	if err = json.Unmarshal(raw, &h); err != nil {
		t.Fatal(err)
	}
	if h.Entry != "alpha" || h.End != "beta" || h.Phase != "sealed" || h.Revision != 3 || h.Terminal != receipt || h.StateDigest == "" {
		t.Fatalf("unbound handoff=%s", raw)
	}
}
