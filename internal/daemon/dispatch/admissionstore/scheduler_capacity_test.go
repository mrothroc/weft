package admissionstore

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestSchedulerProducer_JournalMigration(t *testing.T) {
	ctx := context.Background()
	store := New(filepath.Join(t.TempDir(), "daemon.db"))
	// Seed the historical journal through its real preparation-free publication.
	old, _, err := store.Resolve(ctx, Candidate{Scope: "provider/project", Key: "old-key", Kind: "enqueue", Digest: "old-digest", Placement: "pool", FrozenRequest: []byte(`{"task":"old"}`)}, func() string { return "old-run" })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.immediate(ctx, func(c *sql.Conn) error {
		var version string
		if err := c.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'").Scan(&version); err != nil {
			return err
		}
		var capacityVersion string
		if err := c.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='scheduler_capacity_schema_version'").Scan(&capacityVersion); err != nil {
			return err
		}
		if capacityVersion != schedulerCapacitySchemaVersion || version != "2" {
			t.Fatalf("capacity/root schema markers=%s/%s", capacityVersion, version)
		}
		var count int
		if err := c.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_scheduler_capacity WHERE retired_at IS NULL").Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("migration invented outstanding reservations: %d", count)
		}
		for _, index := range []string{"dispatch_scheduler_capacity_active_occurrence", "dispatch_scheduler_capacity_active_admission"} {
			var ddl string
			if err := c.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='index' AND name=?", index).Scan(&ddl); err != nil {
				return err
			}
			t.Logf("%s %s", index, ddl)
		}
		return nil
	}); err != nil {
		t.Fatalf("durable scheduler cap migration missing: %v", err)
	}
	reopened := New(store.path)
	got, err := reopened.Lookup(ctx, "provider/project", "enqueue", "old-key", "old-digest")
	if err != nil || got.Run.RunID != old.Run.RunID || got.ProviderAdmissionKey != old.ProviderAdmissionKey {
		t.Fatalf("historical admission identity changed: %+v err=%v", got, err)
	}
}
