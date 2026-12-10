//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/sqliteguard"
)

func quiescenceOwner(t *testing.T, f *fixture) *escalation.OwnerMigrationHandle {
	t.Helper()
	s, err := escalation.NewStore(f.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := escalation.OpenMigrationOwner(f.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}
func quiescencePlan(t *testing.T, f *fixture, digest string) sqliteguard.Plan {
	t.Helper()
	root := filepath.Dir(f.config.Path)
	m := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "owner", RepoRoot: root}}
	mapping, err := sqliteguard.MappingDigest(m)
	if err != nil {
		t.Fatal(err)
	}
	return sqliteguard.Plan{ID: "inspection-session", SourceFingerprint: digest, MappingDigest: mapping, ProviderNamespace: "owner", RepoRoot: root, Mappings: m}
}
func TestMaintenanceQuiescenceOneSnapshotAndDigest(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	capture := func() string {
		var digest string
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		err := adhoclease.ObserveMaintenanceForTest(ctx, f.config, func(v adhoclease.MaintenanceQuiescence) error { digest = v.EvidenceDigest; return nil }, func(db *sql.DB) { db.SetMaxOpenConns(2) }, nil, nil)
		if err != nil {
			t.Fatal("baseline capture refused", err)
		}
		return digest
	}
	before := capture()
	called := false
	err := adhoclease.ObserveMaintenanceForTest(t.Context(), f.config, func(v adhoclease.MaintenanceQuiescence) error {
		called = true
		if v.EvidenceDigest != before {
			t.Fatal("mixed or newer source snapshot", v.EvidenceDigest, before)
		}
		return nil
	}, func(db *sql.DB) {
		// A mutation using a root handle rather than the snapshot must be visible,
		// rather than hanging behind the snapshot's only connection.
		db.SetMaxOpenConns(2)
	}, func(tx *sql.Tx) {
		var original int
		if err := tx.QueryRow("SELECT attempt_counter FROM adhoc_run_epochs").Scan(&original); err != nil {
			t.Fatal(err)
		}
		conn, err := f.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()
		if _, err := conn.ExecContext(t.Context(), "UPDATE adhoc_run_epochs SET attempt_counter=attempt_counter+1"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), "CREATE INDEX observation_probe ON adhoc_operations(run_id)"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), "COMMIT"); err != nil {
			t.Fatal(err)
		}
	}, nil)
	if err != nil || !called {
		t.Fatal("complete snapshot refused", err)
	}
	if after := capture(); after == before {
		t.Fatal("native row/schema drift not hashed")
	}
}
func TestMaintenanceQuiescenceInverseLockOrder(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	owner := quiescenceOwner(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	acquired, proceed := make(chan struct{}), make(chan struct{})
	ordinary := make(chan error, 1)
	go func() {
		ordinary <- adhoclease.MaintenanceWriterForTest(ctx, f.store, func() { close(acquired); <-proceed })
	}()
	select {
	case <-acquired:
	case <-ctx.Done():
		t.Fatal("ordinary writer never held continuity lock")
	}
	reservation, err := owner.Reserve(ctx)
	if err != nil {
		close(proceed)
		<-ordinary
		t.Fatal(err)
	}
	defer func() { _ = reservation.Close() }()
	close(proceed)
	// This independent writer's immediate refusal proves the actual SQLite wait
	// edge; the already-held continuity scope proves the opposite native edge.
	probe, err := f.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probe.ExecContext(ctx, "BEGIN IMMEDIATE"); err == nil {
		_, _ = probe.ExecContext(ctx, "ROLLBACK")
		t.Fatal("reserved writer was not exclusive")
	}
	_ = probe.Close()
	called := false
	err = m0inventory.WithQuiescence(ctx, f.config, "", func(string) error { called = true; return nil })
	var refusal *m0inventory.SourceRefusal
	if called || !errors.As(err, &refusal) || refusal.Kind != "maintenance_exclusion_unavailable" {
		t.Fatal("inverse-order wait certified or lost its typed refusal", err)
	}
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ordinary:
		if err != nil {
			t.Fatal("ordinary writer failed after reservation release", err)
		}
	case <-ctx.Done():
		t.Fatal("inverse-order waiter deadlocked cleanup")
	}
	observeClear(t, f)
}
func TestMaintenanceQuiescenceProtectedFenceHandoff(t *testing.T) {
	f := newFixture(t)
	owner := quiescenceOwner(t, f)
	reservation, err := owner.Reserve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reservation.Close() }()
	waiting := make(chan struct{})
	var once sync.Once
	ctx := adhoclease.MaintenanceWaitContextForTest(t.Context(), func() { once.Do(func() { close(waiting) }) })
	ordinary := make(chan error, 1)
	err = m0inventory.WithQuiescence(t.Context(), f.config, "", func(digest string) error {
		go func() { ordinary <- f.store.RotateReferenceIssuer(ctx) }()
		select {
		case <-waiting:
		case <-time.After(time.Second):
			t.Fatal("ordinary native writer did not reach retained continuity lock")
		}
		_, err := reservation.Begin(t.Context(), quiescencePlan(t, f, digest))
		return err
	})
	if err != nil {
		t.Fatal("same-writer fence handoff failed", err)
	}
	select {
	case err := <-ordinary:
		var blocked *sqliteguard.MaintenanceError
		if !errors.As(err, &blocked) {
			t.Fatal("post-handoff ordinary writer not fenced", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("writer not released after inspection scope")
	}
}
func TestMaintenanceQuiescenceBeforeBeginAndRestart(t *testing.T) {
	f := newFixture(t)
	owner := quiescenceOwner(t, f)
	digest := observeClear(t, f)
	reservation, err := owner.Reserve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("coordinator interrupted before Begin")
	if err := m0inventory.WithQuiescence(t.Context(), f.config, digest, func(string) error { return sentinel }); err != sentinel {
		t.Fatal("interruption changed", err)
	}
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := reservation.Begin(t.Context(), quiescencePlan(t, f, digest)); err == nil {
		t.Fatal("closed crash scope authorized Begin")
	}
	if err := f.store.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	reservation, err = owner.Reserve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reservation.Close() }()
	called := false
	err = m0inventory.WithQuiescence(t.Context(), f.config, digest, func(string) error { called = true; return nil })
	var refusal *m0inventory.SourceRefusal
	if called || !errors.As(err, &refusal) || refusal.Kind != "maintenance_source_drift" {
		t.Fatal("stale source checkpoint accepted", err)
	}
	err = m0inventory.WithQuiescence(t.Context(), f.config, "", func(fresh string) error {
		_, err := reservation.Begin(t.Context(), quiescencePlan(t, f, fresh))
		return err
	})
	if err != nil {
		t.Fatal("fresh restart did not hand off", err)
	}
	restarted, err := escalation.OpenMigrationOwner(f.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restarted.Close() }()
	state, err := restarted.State(t.Context())
	if err != nil || state.Phase != "maintenance" {
		t.Fatal("committed fence lost on restart", state, err)
	}
}

type quiescenceStartObserver struct {
	execproc.ProcessObserver
	started chan struct{}
}

func (o quiescenceStartObserver) Started(ctx context.Context, id execproc.ProcessIdentity) error {
	if err := o.ProcessObserver.Started(ctx, id); err != nil {
		return err
	}
	close(o.started)
	return nil
}
func TestMaintenanceQuiescenceObservedProcessDrain(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	ctx, cancel := context.WithTimeout(executor.WithLeaseBinding(t.Context(), g.Binding()), 5*time.Second)
	defer cancel()
	read, write := io.Pipe()
	defer func() { _ = read.Close(); _ = write.Close() }()
	started := make(chan struct{})
	native := quiescenceStartObserver{ProcessObserver: f.store.NewProcessObserver(g), started: started}
	runctx := execproc.WithProcessObserver(f.store.ProcessContext(ctx, g), native)
	done := make(chan execproc.Result, 1)
	go func() {
		done <- execproc.Run(runctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "read line"}, Stdin: read, WaitDelay: time.Second})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("real process did not reach native observer")
	}
	called := false
	err := m0inventory.WithQuiescence(ctx, f.config, "", func(string) error { called = true; return nil })
	if called || err == nil {
		t.Fatal("live process certified")
	}
	if _, err := write.Write([]byte("finish\n")); err != nil {
		t.Fatal(err)
	}
	_ = write.Close()
	select {
	case result := <-done:
		if result.Class != execproc.Success {
			t.Fatal("real observed child did not drain", result.Err)
		}
	case <-ctx.Done():
		t.Fatal("child did not join")
	}
	if err := f.store.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	observeClear(t, f)
}

func TestMaintenanceQuiescenceCohortBeforeBegin(t *testing.T) {
	first, second := newFixture(t), newFixture(t)
	firstOwner, secondOwner := quiescenceOwner(t, first), quiescenceOwner(t, second)
	a, err := sqliteguard.FileIdentity(first.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := sqliteguard.FileIdentity(second.config.Path)
	if err != nil {
		t.Fatal(err)
	}
	if b < a {
		first, second = second, first
		firstOwner, secondOwner = secondOwner, firstOwner
	}
	grant := second.grant(t)
	attempt := func() (begins int, result error) {
		one, err := firstOwner.Reserve(t.Context())
		if err != nil {
			return 0, err
		}
		defer func() { _ = one.Close() }()
		two, err := secondOwner.Reserve(t.Context())
		if err != nil {
			return 0, err
		}
		defer func() { _ = two.Close() }()
		result = m0inventory.WithQuiescence(t.Context(), first.config, "", func(firstDigest string) error {
			return m0inventory.WithQuiescence(t.Context(), second.config, "", func(secondDigest string) error {
				// Both actual inspection scopes and both physical writers are held before
				// the first fence. A late refusal cannot leave an earlier Begin behind.
				if _, err := one.Begin(t.Context(), quiescencePlan(t, first, firstDigest)); err != nil {
					return err
				}
				begins++
				if _, err := two.Begin(t.Context(), quiescencePlan(t, second, secondDigest)); err != nil {
					return err
				}
				begins++
				return nil
			})
		})
		return
	}
	count, err := attempt()
	var refusal *m0inventory.SourceRefusal
	if count != 0 || !errors.As(err, &refusal) || refusal.Kind != "maintenance_quiescence_unproven" {
		t.Fatal("late cohort refusal admitted Begin", count, err)
	}
	state, err := firstOwner.State(t.Context())
	if err != nil || state.Phase != "legacy" {
		t.Fatal("first owner changed before every observation cleared", state, err)
	}
	if err := second.store.Fence(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	if count, err := attempt(); err != nil || count != 2 {
		t.Fatal("drained cohort did not hand off", count, err)
	}
}
