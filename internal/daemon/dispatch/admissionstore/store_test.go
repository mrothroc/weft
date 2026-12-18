package admissionstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
)

func candidate() Candidate {
	return Candidate{Scope: "owner/queue", Kind: "enqueue", Key: "producer-key", Digest: "canonical-input", FrozenRequest: []byte(`{"request":"frozen"}`), SessionRef: "session"}
}
func TestLookupIsExistingOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "daemon.db")
	c := candidate()
	_, err := New(path).Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("lookup err=%v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cold lookup created directory: %v", err)
	}
}
func TestConcurrentResolveOneMintOneRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	var mints atomic.Int32
	var wg sync.WaitGroup
	const n = 12
	records := make(chan Record, n)
	errs := make(chan error, n)
	created := atomic.Int32{}
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, newRecord, err := New(path).Resolve(context.Background(), candidate(), func() string { mints.Add(1); return "run-winner" })
			if err != nil {
				errs <- err
				return
			}
			if newRecord {
				created.Add(1)
			}
			records <- r
		}()
	}
	wg.Wait()
	close(records)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for r := range records {
		if r.Run.RunID != "run-winner" || r.SessionRef != "session" {
			t.Fatalf("winner lost: %+v", r)
		}
	}
	if mints.Load() != 1 || created.Load() != 1 {
		t.Fatalf("mint=%d created=%d", mints.Load(), created.Load())
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM dispatch_admissions`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("durable count=%d err=%v", count, err)
	}
}
func TestReplayRestartConflictAndTimestamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	c := candidate()
	mints := 0
	mint := func() string { mints++; return "independent-run" }
	r, created, err := New(path).Resolve(t.Context(), c, mint)
	if err != nil || !created {
		t.Fatalf("resolve created=%v err=%v", created, err)
	}
	if !r.Run.DispatchedAt.IsZero() {
		t.Fatal("preparation stamped dispatch time")
	}
	first := time.Date(2026, 10, 1, 0, 0, 0, 123456789, time.UTC)
	run, err := New(path).Stamp(t.Context(), r, first)
	if err != nil {
		t.Fatal(err)
	}
	later, err := New(path).Stamp(t.Context(), r, first.Add(time.Hour))
	if err != nil || !later.DispatchedAt.Equal(run.DispatchedAt) {
		t.Fatalf("stamp changed: %v err=%v", later, err)
	}
	replay, newRecord, err := New(path).Resolve(t.Context(), c, mint)
	if err != nil || newRecord || mints != 1 {
		t.Fatalf("reopen created=%v mint=%d err=%v", newRecord, mints, err)
	}
	if replay.Run.RunID != r.Run.RunID || replay.ProviderAdmissionKey != r.ProviderAdmissionKey || !reflect.DeepEqual(replay.FrozenRequest, c.FrozenRequest) || !replay.Run.DispatchedAt.Equal(first) {
		t.Fatalf("replay lost frozen facts: %+v", replay)
	}
	c.Digest = "changed-input"
	if _, _, err := New(path).Resolve(t.Context(), c, mint); !errors.Is(err, ErrConflict) || mints != 1 {
		t.Fatalf("conflict mint=%d err=%v", mints, err)
	}
	bad := r
	bad.Run.RunID = "other-run"
	if _, err := New(path).Stamp(t.Context(), bad, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong record stamp err=%v", err)
	}
}
func TestIndependentOperationAndAuthorityScopes(t *testing.T) {
	store := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := candidate()
	mint := func() string { return c.Kind + "-" + c.Scope }
	a, _, err := store.Resolve(t.Context(), c, mint)
	if err != nil {
		t.Fatal(err)
	}
	c.Kind = "redispatch"
	c.SessionRef = "redispatch-session"
	c.PredecessorRunID = a.Run.RunID
	b, _, err := store.Resolve(t.Context(), c, mint)
	if err != nil {
		t.Fatal(err)
	}
	if b.Run.RunID == a.Run.RunID || b.ProviderAdmissionKey == a.ProviderAdmissionKey || b.Run.PredecessorRunID != a.Run.RunID {
		t.Fatal("new-run predecessor/operation scope lost")
	}
	c.Scope = "different-owner"
	c.SessionRef = "different-owner-session"
	c.PredecessorRunID = ""
	d, _, err := store.Resolve(t.Context(), c, mint)
	if err != nil {
		t.Fatal(err)
	}
	if d.ProviderAdmissionKey == b.ProviderAdmissionKey {
		t.Fatal("owner scope collided")
	}
}
func TestUnsupportedMarkerRefusesWithoutMint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	store := New(path)
	c := candidate()
	_, _, err := store.Resolve(t.Context(), c, func() string { return "run" })
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := db.Exec(`UPDATE _dispatch_admission_meta SET value='future' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	c.Key = "new-key"
	minted := false
	if _, _, err := store.Resolve(t.Context(), c, func() string { minted = true; return "other" }); err == nil || minted {
		t.Fatalf("unsupported marker mint=%v err=%v", minted, err)
	}
}
func TestDaemonTableOwnershipCoexistsWithEscalations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	c := candidate()
	_, _, err := New(path).Resolve(t.Context(), c, func() string { return "run" })
	if err != nil {
		t.Fatal(err)
	}
	esc, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := esc.Close(); err != nil {
			t.Error(err)
		}
	})
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	})
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	checkInventory := func(inventory []string) error {
		want := []string{"_dispatch_admission_meta", "adhoc_execution_drains", "adhoc_grants", "adhoc_operations", "adhoc_run_epochs", "adhoc_task_bindings", "dispatch_admission_recoveries", "dispatch_admission_session_fences", "dispatch_admissions", "dispatch_enqueue_attempts", "dispatch_enqueue_submissions", "dispatch_placement_terminal_observations", "dispatch_preparations", "dispatch_provider_evidence", "dispatch_provider_handles", "dispatch_scheduler_capacity"}
		want = append(want, inventory...)
		sort.Strings(want)
		if !reflect.DeepEqual(names, want) {
			return fmt.Errorf("daemon tables=%v want=%v", names, want)
		}
		return nil
	}
	inventory := escalation.PhysicalTableNames()
	if err := checkInventory(inventory); err != nil {
		t.Fatal(err)
	}
	t.Run("omitted owner table is refused", func(t *testing.T) {
		for i, omitted := range inventory {
			t.Run(omitted, func(t *testing.T) {
				incomplete := append([]string(nil), inventory[:i]...)
				incomplete = append(incomplete, inventory[i+1:]...)
				if err := checkInventory(incomplete); err == nil {
					t.Fatalf("coexistence accepted inventory missing %q", omitted)
				}
			})
		}
	})
}
func TestInvalidCandidateCreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	c := candidate()
	c.Key = " "
	if _, _, err := New(path).Resolve(t.Context(), c, func() string { return "run" }); err == nil {
		t.Fatal("invalid key accepted")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refusal opened journal: %v", err)
	}
}

func TestCancelledMintCannotCommitAnAdmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	store := New(path)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := candidate()
	if _, _, err := store.Resolve(ctx, c, func() string { cancel(); return "uncommitted-entropy" }); err == nil {
		t.Fatal("cancelled admission committed")
	}
	if _, err := store.Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancelled transaction retained identity: %v", err)
	}
	r, created, err := store.Resolve(t.Context(), c, func() string { return "committed-run" })
	if err != nil || !created || r.Run.RunID != "committed-run" {
		t.Fatalf("next validated admission created=%v err=%v", created, err)
	}
}

func TestEscalationFirstJournalLookupCreatesNoTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	esc, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := esc.Close(); err != nil {
		t.Fatal(err)
	}
	c := candidate()
	store := New(path)
	if _, err := store.Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("identity cold lookup=%v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('dispatch_admissions','_dispatch_admission_meta')`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cold lookup created tables count=%d err=%v", count, err)
	}
	if _, _, err := store.Resolve(t.Context(), c, func() string { return "new-run" }); err != nil {
		t.Fatal(err)
	}
	reopened, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := reopened.ListPendingEscalations(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestProviderAdmissionKeyEncoding(t *testing.T) {
	check := func(t *testing.T, r Record, prefix string, fields ...string) {
		t.Helper()
		h := sha256.New()
		for _, field := range fields {
			if err := binary.Write(h, binary.BigEndian, uint64(len(field))); err != nil {
				t.Fatal(err)
			}
			h.Write([]byte(field))
		}
		if len(r.ProviderAdmissionKey) != 84 || r.ProviderAdmissionKey != fmt.Sprintf("%s%x", prefix, h.Sum(nil)) {
			t.Errorf("expected %s and full tuple digest (84 bytes), got %d bytes", prefix, len(r.ProviderAdmissionKey))
		}
	}
	t.Run("v1", func(t *testing.T) {
		s := New(filepath.Join(t.TempDir(), "daemon.db"))
		seen := map[string]bool{}
		for _, scope := range []string{"one", "two"} {
			for _, key := range []string{"producer", strings.Repeat("é", 128)} {
				c := candidate()
				c.Scope, c.Key, c.SessionRef = scope, key, ""
				r, _, err := s.Resolve(t.Context(), c, func() string { return fmt.Sprintf("run-%d", len(seen)) })
				if err != nil {
					t.Fatal(err)
				}
				check(t, r, "admission:v1:sha256:", r.Scope, c.Kind, c.Key)
				if seen[r.ProviderAdmissionKey] {
					t.Fatal("distinct occurrences shared a key")
				}
				seen[r.ProviderAdmissionKey] = true
			}
		}
	})
	t.Run("v2", func(t *testing.T) {
		_, r := publishedPreparation(t)
		check(t, r, "admission:v2:sha256:", r.Scope, r.Kind, r.Key, r.Run.RunID)
	})
}

func TestLegacyPreparedProviderKeyReplay(t *testing.T) {
	s, r := publishedPreparation(t)
	tuple, err := json.Marshal([]string{r.Scope, r.Kind, r.Key, r.Run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	legacy := "admission:v2:" + string(tuple)
	ctx := t.Context()
	err = s.immediate(ctx, func(c *sql.Conn) error {
		state, err := loadSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		state.Provider.Binding.ProviderAdmissionKey = legacy
		if _, err = c.ExecContext(ctx, "UPDATE dispatch_admissions SET provider_admission_key=? WHERE run_id=?", legacy, r.Run.RunID); err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, "UPDATE dispatch_enqueue_submissions SET provider_admission_key=? WHERE run_id=?", legacy, r.Run.RunID); err != nil {
			return err
		}
		return saveSubmission(ctx, c, r, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	reopened := New(s.path)
	got, err := reopened.Lookup(ctx, candidate().Scope, r.Kind, r.Key, r.Digest)
	if err != nil || got.Run.RunID != r.Run.RunID || got.ProviderAdmissionKey != legacy {
		t.Fatalf("legacy lookup lost stored identity: %v", err)
	}
	epoch, err := reopened.BeginProviderEpoch(ctx, got)
	if err != nil || epoch.Binding.ProviderAdmissionKey != legacy || epoch.Binding.RunID != r.Run.RunID || epoch.Generation != "1" {
		t.Fatalf("legacy epoch lost stored binding: %v", err)
	}
}
