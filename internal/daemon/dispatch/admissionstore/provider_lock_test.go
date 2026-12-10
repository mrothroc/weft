package admissionstore

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type preparationLocker interface {
	WithPreparationLock(context.Context, string, func() error) error
}

func TestProviderPreparationLockExcludesIndependentOwner(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	id := "locked-prep"
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), prepRequest(t, id), time.Now()); err != nil {
		t.Fatal(err)
	}
	first, ok := any(s).(preparationLocker)
	if !ok {
		t.Fatal("missing process-owned preparation lock")
	}
	second, ok := any(New(s.path)).(preparationLocker)
	if !ok {
		t.Fatal("missing second preparation lock")
	}
	if err := first.WithPreparationLock(t.Context(), id, func() error {
		err := second.WithPreparationLock(t.Context(), id, func() error { t.Error("live preparation owner stolen"); return nil })
		if !errors.Is(err, ErrPreparationBusy) {
			t.Fatal("lock did not refuse contender", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := second.WithPreparationLock(t.Context(), id, func() error { return nil }); err != nil {
		t.Fatal("closed owner did not release lock", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := first.WithPreparationLock(ctx, id, func() error { t.Error("cancelled lock callback reached"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestProviderPreparationRejectsNoncanonicalDigestBeforeOpening(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "missing", "daemon.db"))
	p := preparationPort(t, s)
	if err := p.PrepareSession(t.Context(), "scope", "enqueue", "key", strings.Repeat("G", 64), prepRequest(t, "bad-digest"), time.Now()); err == nil {
		t.Fatal("invalid input digest created host intent")
	}
	if _, err := s.open(t.Context(), false); !errors.Is(err, ErrNotFound) {
		t.Fatal("invalid digest opened store", err)
	}
}
