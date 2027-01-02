package readiness

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/reconcilefixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func (f *fixture) locks(t *testing.T, available bool) {
	t.Helper()
	for _, dir := range []string{f.Clone + "/.git", f.Mirror} {
		file, err := os.OpenFile(dir+"/"+lockName, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		held, err := plugin.TryExclusiveFileLock(file)
		if closeErr := file.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil || held != available {
			t.Fatalf("%s available=%v want %v: %v", dir, held, available, err)
		}
	}
}

func TestProbeLiveRunRefusesRefreshAndReleasesLocks(t *testing.T) {
	f := setup(t)
	base := filepath.Dir(f.Clone)
	inputs := runtimepath.Inputs{Home: base, TempDir: base, RuntimeDir: filepath.Join(base, "runtime"), AuthorityDir: filepath.Join(base, "authority")}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	journal := admissionstore.New(filepath.Join(f.Clone, ".weft", "daemon.db"))
	admission := reconcilefixture.Admit(t, journal, "manual", "adhoc")
	store, err := journal.OpenAdhocAuthority(t.Context(), layout, inputs)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Acquire(t.Context(), adhoclease.GrantRequest{SourceRoot: f.Clone, Admission: admission, TTL: time.Minute, Cadence: time.Second})
	if closeErr := store.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	// Keep the runtime files out of status so dirt cannot mask a missed guard.
	if err := os.WriteFile(filepath.Join(f.Clone, ".git", "info", "exclude"), []byte(".weft/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	released := false
	f.AcquireRunGuard = func(ctx context.Context, clone string) (RunGuard, error) {
		f.locks(t, false)
		if clone != f.Clone {
			t.Fatal(clone)
		}
		reader, err := dispatch.OpenExistingIssuer(ctx, clone, inputs)
		if err != nil {
			t.Fatal(err)
		}
		var active int
		err = reader.InspectRun(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, "SELECT count(*) FROM adhoc_grants WHERE source_root=? AND state='active'", clone).Scan(&active)
		})
		if closeErr := reader.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil || active != 1 {
			t.Fatalf("active=%d: %v", active, err)
		}
		return RunGuard{Clone: clone, Drained: active == 0, Release: func() error { released = true; return nil }}, nil
	}
	f.check(t, IntegrationUnproven, f.a)
	f.locks(t, true)
	if !released || slices.Contains(f.calls, "fetch") || slices.Contains(f.calls, "merge") {
		t.Fatal(released, f.calls)
	}
	for _, dir := range []string{f.Clone, f.Mirror} {
		if git(t, dir, "rev-parse", "HEAD") != f.a {
			t.Fatal(dir)
		}
	}
}

func TestProbeRefreshLockWindow(t *testing.T) {
	f := setup(t)
	f.before = func(op string) {
		switch op {
		case "fetch", "merge":
			f.locks(t, false)
		case "merge-base", "rev-list":
			f.locks(t, true)
		}
	}
	f.check(t, Ready, f.a)
	f.locks(t, true)
}
