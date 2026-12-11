package weftlocal

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestLazyOutboxDeadlineWhileFirstOpenIsInProgress(t *testing.T) {
	tests := []struct {
		name string
		call func(context.Context, *lazyStore) error
	}{
		{"listing", func(ctx context.Context, s *lazyStore) error {
			_, err := s.ListPendingEscalations(ctx, "", 10)
			return err
		}},
		{"recovery", func(ctx context.Context, s *lazyStore) error {
			return s.DeliverPendingEscalation(ctx, "pause", func(storage.PendingEscalation) error {
				return errors.New("unexpected delivery")
			})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, path := existingOutboxProject(t)
			s := newLazyStore(path, root, false)
			entered, resume := make(chan struct{}), make(chan struct{})
			s.handle = storeinit.NewLazyHandleContext(func(ctx context.Context) (storage.Store, error) {
				close(entered)
				<-resume
				return storeinit.OpenSQLiteContext(ctx, path, root, false)
			}, nil)
			first := make(chan error, 1)
			go func() {
				_, err := s.resolve()
				first <- err
			}()
			defer func() {
				close(resume)
				if err := <-first; err != nil {
					t.Error(err)
				}
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			}()
			<-entered

			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tt.call(ctx, s) }()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("outbox request returned %v, want deadline exceeded", err)
				}
			case <-time.After(time.Second):
				t.Fatal("outbox request still blocked one second into a 50 ms request")
			}
		})
	}
}

func TestLazyOutboxDeadlineWhileProjectStoreLockIsHeld(t *testing.T) {
	root, path := existingOutboxProject(t)
	guard, err := storepaths.LockProjectStore(filepath.Dir(path), false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	s := newLazyStore(path, root, false)
	defer s.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = s.ListPendingEscalations(ctx, "", 10)
	if took := time.Since(start); took > time.Second || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("outbox listing with project store lock held took %s on a 50 ms request: %v", took.Round(time.Millisecond), err)
	}
}

func existingOutboxProject(t *testing.T) (string, string) {
	t.Helper()
	root, path := initializedLazyStoreProject(t)
	s, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return root, path
}
