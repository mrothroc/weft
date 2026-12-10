package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestDecisionSelectionWriterWinsBeforeRevocation(t *testing.T) {
	f := selectionFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	f.trace.Reset(func(ctx context.Context, q string) error {
		if strings.HasPrefix(q, "insert into decision_selection_authorizations") {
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
	go func() { _, err := f.l.AuthorizeDecisionSelection(ctx, f.s, f.p); done <- err }()
	released, joined := false, false
	defer func() {
		cancel()
		if !released {
			close(release)
		}
		if !joined {
			<-done
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("selection did not enter receipt statement")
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
	other.SetMaxOpenConns(1)
	if _, err = other.ExecContext(t.Context(), `PRAGMA busy_timeout=0`); err != nil {
		t.Fatal(err)
	}
	if _, err = other.ExecContext(t.Context(), `UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?`, f.grant.RowID); err == nil {
		t.Fatal("revocation crossed selection writer")
	}
	close(release)
	released = true
	select {
	case err = <-done:
		joined = true
	case <-ctx.Done():
		t.Fatal("selection did not commit")
	}
	if err != nil {
		t.Fatal(err)
	}
	f.trace.Reset(nil)
	if _, err = other.ExecContext(t.Context(), `UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?`, f.grant.RowID); err != nil {
		t.Fatal("post-commit revocation failed", err)
	}
	if _, err = f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("revoked holder authorized new append", err)
	}
	var count int
	if err = f.s.DB().QueryRow(`SELECT count(*) FROM decision_selection_authorizations`).Scan(&count); err != nil || count != 1 {
		t.Fatal("authorized evidence lost", err)
	}
}
