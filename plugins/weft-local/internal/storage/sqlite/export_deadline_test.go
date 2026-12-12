//go:build unix

package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Hold cancellation propagation to database/sql's child context until WithTx
// returns. A parent closes Done before it finishes canceling its children.
type delayedTxCancellation struct {
	context.Context
	release chan struct{}
}

func (delayedTxCancellation) Value(any) any { return nil }

func (c delayedTxCancellation) AfterFunc(f func()) func() bool {
	return context.AfterFunc(c.Context, func() {
		<-c.release
		f()
	})
}

func TestMutationExportBodyDeadlineBeforeTxCancellation(t *testing.T) {
	testMutationExportBodyDeadline(t, true)
}

func TestMutationExportBodyDeadline(t *testing.T) {
	testMutationExportBodyDeadline(t, false)
}

func testMutationExportBodyDeadline(t *testing.T, delayChild bool) {
	for _, remove := range []bool{false, true} {
		t.Run(fmt.Sprintf("remove=%t", remove), func(t *testing.T) {
			root := t.TempDir()
			s, trace := sqlite.NewRenewalTraceStoreForTest(t, root, true)
			p, err := s.CreateProject(t.Context(), model.CreateProject{Name: "export context"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
			defer cancel()
			if delayChild {
				release := make(chan struct{})
				defer close(release)
				ctx = delayedTxCancellation{Context: ctx, release: release}
			}
			deadline, _ := ctx.Deadline()
			hit, matched := false, false
			trace.Reset(func(sqlctx context.Context, q string) error {
				if q == "pragma database_list" {
					hit = true
					got, ok := sqlctx.Deadline()
					matched = ok && got.Equal(deadline)
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			err = s.WithTx(ctx, func(tx storage.Store) error {
				if remove {
					return tx.DeleteProject(ctx, p.ID)
				}
				_, e := tx.CreateProject(ctx, model.CreateProject{Name: "must not export"})
				return e
			})
			statements := trace.Statements()
			trace.Reset(nil)
			if !hit {
				t.Fatal("export setup PRAGMA barrier not reached")
			}
			if !matched {
				t.Error("export PRAGMA must inherit the body deadline")
			}
			if !errors.Is(err, context.DeadlineExceeded) || mutationCount(statements, "commit") != 0 {
				t.Errorf("expired export body must not commit or acknowledge: %v", err)
			}
			if _, err = s.GetProject(t.Context(), p.ID); err != nil {
				t.Errorf("expired export removal changed committed data: %v", err)
			}
		})
	}
}

func TestWithTxCanceledBodyBeforeTxCancellation(t *testing.T) {
	s, trace := sqlite.NewRenewalTraceStoreForTest(t, t.TempDir(), false)
	p, err := s.CreateProject(t.Context(), model.CreateProject{Name: "no mirrors"})
	if err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	ctx := delayedTxCancellation{Context: parent, release: release}
	trace.Reset(nil)
	var published bool
	err = s.WithTx(ctx, func(tx storage.Store) error {
		if err := tx.DeleteProject(ctx, p.ID); err != nil {
			return err
		}
		if !sqlite.AfterCommit(tx, func() { published = true }) {
			t.Fatal("failed to register post-commit effect")
		}
		cancel()
		// Model a best-effort read that observes cancellation but returns success.
		if _, err := tx.GetProject(ctx, p.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("read missed cancellation: %v", err)
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || mutationCount(trace.Statements(), "commit") != 0 || published {
		t.Errorf("canceled body returned %v, published=%t, statements=%v", err, published, trace.Statements())
	}
	if _, err := s.GetProject(t.Context(), p.ID); err != nil {
		t.Errorf("canceled delete changed committed data: %v", err)
	}
}
