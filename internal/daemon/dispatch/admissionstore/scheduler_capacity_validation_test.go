package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// schedulerCapacityConn returns a pinned connection to a journal whose
// scheduler capacity schema is initialized, plus a hook to alter it first.
func schedulerCapacityConn(t *testing.T, alter string) *sql.Conn {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.immediate(t.Context(), func(c *sql.Conn) error {
		if err := initialize(t.Context(), c, s.path); err != nil {
			return err
		}
		if alter == "" {
			return nil
		}
		_, err := c.ExecContext(t.Context(), alter)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

// A deadline during schema validation is the caller's deadline, not evidence
// that the retained schema conflicts with the expected one.
func TestSchedulerCapacitySchemaValidationKeepsCancellation(t *testing.T) {
	c := schedulerCapacityConn(t, "")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	err := validateSchedulerCapacitySchema(ctx, c, schedulerCapacitySchema)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrConflict) {
		t.Fatalf("validation under an expired deadline = %v; want the deadline, not a conflict", err)
	}
}

func TestSchedulerCapacitySchemaValidationConflicts(t *testing.T) {
	c := schedulerCapacityConn(t, "")
	if err := validateSchedulerCapacitySchema(t.Context(), c, schedulerCapacitySchema); err != nil {
		t.Fatalf("intact schema: %v", err)
	}
	name := schedulerCapacityFirstTrigger(t)
	for _, tc := range []struct{ name, alter string }{
		{"missing object", "DROP TRIGGER " + name},
		{"changed definition", "DROP TRIGGER " + name + "; CREATE TRIGGER " + name + " BEFORE DELETE ON _dispatch_admission_meta BEGIN SELECT 1; END"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := schedulerCapacityConn(t, tc.alter)
			if err := validateSchedulerCapacitySchema(t.Context(), c, schedulerCapacitySchema); !errors.Is(err, ErrConflict) {
				t.Fatalf("%s = %v; want ErrConflict", tc.name, err)
			}
		})
	}
}

func schedulerCapacityFirstTrigger(t *testing.T) string {
	t.Helper()
	const marker = "CREATE TRIGGER IF NOT EXISTS "
	for i := 0; i+len(marker) <= len(schedulerCapacitySchema); i++ {
		if schedulerCapacitySchema[i:i+len(marker)] == marker {
			rest := schedulerCapacitySchema[i+len(marker):]
			for j, r := range rest {
				if r == ' ' || r == '\n' || r == '\t' {
					return rest[:j]
				}
			}
		}
	}
	t.Fatal("scheduler capacity schema declares no trigger")
	return ""
}
