package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestDecisionPublicationRevokeAndExpiryWriterBarrier(t *testing.T) {
	for _, arm := range []string{"revoke-first", "expire-while-waiting", "live-control"} {
		t.Run(arm, func(t *testing.T) {
			f := selectionFixture(t)
			p := publicationCandidate(t, f)
			if _, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); err != nil {
				t.Fatal(err)
			}
			// Advisory read is deliberately outside the authoritative transaction.
			if reason, err := f.l.CheckLeaseRef(f.ctx, f.grant.Run.Lease); err != nil || reason != "" {
				t.Fatal("advisory check", reason, err)
			}
			other, err := sql.Open("sqlite", f.s.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := other.Close(); err != nil {
					t.Error(err)
				}
			}()
			tx, err := other.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err = tx.ExecContext(t.Context(), `UPDATE task_queue SET id=id WHERE 0`); err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			defer cancel()
			f.trace.Reset(func(ctx context.Context, query string) error {
				if strings.HasPrefix(query, "update task_queue ") {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			})
			done := make(chan error, 1)
			go func() { _, err := f.l.PublishDecision(ctx, f.s, p, publicationPause); done <- err }()
			joined := false
			defer func() {
				cancel()
				_ = tx.Rollback()
				unblock()
				if !joined {
					<-done
				}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("native writer not reached")
			}
			switch arm {
			case "revoke-first":
				if _, err = tx.ExecContext(t.Context(), `UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?`, f.grant.RowID); err != nil {
					t.Fatal(err)
				}
			case "expire-while-waiting":
				f.clock.Add(int64(2 * time.Minute))
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			// Only the first writer statement is paused; subsequent statements run normally.
			f.trace.Reset(nil)
			unblock()
			select {
			case err = <-done:
				joined = true
			case <-ctx.Done():
				t.Fatal("authorization did not finish")
			}
			if arm == "live-control" {
				if err != nil {
					t.Fatal("live positive control", err)
				}
			} else if !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatal("lost authority not fenced", err)
			}
			var count int
			if err = f.s.DB().QueryRow(`SELECT count(*) FROM decision_publication_receipts`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if (count == 1) != (arm == "live-control") {
				t.Fatal("receipt count", count)
			}
		})
	}
}
