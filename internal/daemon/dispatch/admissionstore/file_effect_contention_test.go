package admissionstore

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOccurrenceFilePreparationPreservesBusyRefusal(t *testing.T) {
	s, r := journalFixture(t)
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.ExecContext(t.Context(), `ROLLBACK`) }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	effects := 0
	err = New(s.path).WithOccurrenceEffectLock(ctx, r, func() error { effects++; return nil })
	if !errors.Is(err, ErrEffectBusy) || effects != 0 {
		t.Fatalf("source file reservation lost busy refusal: error=%v context=%v effects=%d", err, ctx.Err(), effects)
	}
	if _, err = c.ExecContext(t.Context(), `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	if err = New(s.path).WithOccurrenceEffectLock(t.Context(), r, func() error { effects++; return nil }); err != nil || effects != 1 {
		t.Fatalf("released source reservation did not admit effect: effects=%d error=%v", effects, err)
	}
}
