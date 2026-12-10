//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// The budget expires while the provider reserve is in flight, so no
// reservation is recorded. The caller sees its own deadline, never an
// admission conflict, and the intent is left for recovery to release.
func TestPreparationExpiringDuringReserveReportsTheDeadline(t *testing.T) {
	for _, entry := range []string{"dispatch/pool", "enqueue"} {
		t.Run(entry, func(t *testing.T) {
			deps, p, prepare := deadlineFixture(t, entry)
			deps.PreparationTimeout = time.Hour
			p.block, p.blocked = "begin", make(chan struct{})
			caller, expire, _ := preparationTimer(t)
			go func() {
				<-p.blocked
				expire()
			}()
			q, err := prepare(caller, dispatch.NewService(deps))
			if err == nil {
				q.finalize(context.Background())
			}
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, admissionstore.ErrConflict) || errors.Is(err, admissionstore.ErrPreparationUnreserved) {
				t.Fatalf("expiry during reserve = %v; want only the caller's deadline", err)
			}
			if phases := preparationPhases(t, filepath.Join(deps.ProjectRoot, "daemon.db")); len(phases) != 1 || phases[0] != "release_pending" {
				t.Fatalf("preparation phases = %v; want one release_pending intent for recovery", phases)
			}
		})
	}
}

func preparationPhases(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	rows, err := db.QueryContext(t.Context(), "SELECT phase FROM dispatch_preparations ORDER BY created_at")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var out []string
	for rows.Next() {
		var phase string
		if err := rows.Scan(&phase); err != nil {
			t.Fatal(err)
		}
		out = append(out, phase)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
