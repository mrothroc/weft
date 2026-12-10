package adhoclease_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestM0WriterHoldingPathsBorrowConnection(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "genesis"
		if legacy {
			name = "enrollment"
		}
		t.Run(name, func(t *testing.T) {
			f := newUnopenedFixture(t, legacy)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if legacy {
				if _, err := adhoclease.EnrollIssuer(ctx, f.config, false); err != nil {
					t.Fatal("enrollment must complete on its borrowed writer:", err)
				}
			}
			var err error
			f.store, err = adhoclease.Open(ctx, f.config)
			if err != nil {
				t.Fatal("genesis must complete on its borrowed writer:", err)
			}
			grant, err := f.store.Acquire(ctx, f.request)
			if err != nil {
				t.Fatal("continuity transition:", err)
			}
			db, err := sql.Open("sqlite", f.config.Path+"?mode=rw&_pragma=foreign_keys(1)&_pragma=busy_timeout(0)")
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if e := db.Close(); e != nil {
					t.Error(e)
				}
			}()
			db.SetMaxOpenConns(1)
			restore := adhoclease.SwapCheckpointWriterForTest(f.store, db)
			defer restore()
			if err = f.store.RecordIntent(ctx, grant, operation(t, "progress"), adhoclease.Active); err != nil {
				t.Fatal("RecordIntent must not request a second writer:", err)
			}
			if waits := db.Stats().WaitCount; waits != 0 {
				t.Fatalf("nested connection acquisition: %d waits", waits)
			}
		})
	}
}
