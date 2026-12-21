package reconciliation

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/reconcilefixture"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestReconcileReportsRunAndLeaseGaps(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	check(err)
	root := filepath.Join(base, "project")
	check(os.Mkdir(root, 0700))
	path := filepath.Join(root, ".weft", "daemon.db")
	inputs := runtimepath.Inputs{Home: base, TempDir: base, RuntimeDir: filepath.Join(base, "runtime"), AuthorityDir: filepath.Join(base, "authority")}
	layout, err := inputs.Layout()
	check(err)
	journal := admissionstore.New(path)
	a := reconcilefixture.Admit(t, journal, "local", "adhoc")
	store, err := journal.OpenAdhocAuthority(ctx, layout, inputs)
	check(err)
	defer func() { check(store.Close()) }()
	g, err := store.Acquire(ctx, adhoclease.GrantRequest{SourceRoot: root, Admission: a, TaskRef: "7", TTL: time.Minute, Cadence: time.Second})
	check(err)
	op, err := adhoclease.NewOperation("reserve", map[string]string{"value": "fixture"})
	check(err)
	check(store.RecordIntent(ctx, g, op, adhoclease.Acquiring))
	b, err := store.RequestTaskBinding(ctx, g, reconcilefixture.Owner, "store", "actor")
	check(err)
	check(store.WithGrantEffect(ctx, g, op, adhoclease.Acquiring, func() error { return nil }))
	check(store.Confirm(ctx, g, op, store.Receipt(g, op)))
	check(store.RememberTaskReservation(ctx, g, b, op, []byte(`{"fixture":true}`)))
	check(store.ActivateTaskBinding(ctx, g, b))
	ack, err := store.Renew(ctx, g)
	check(err)
	now := ack.ExpiresAt
	src := Source{Root: root, Inputs: inputs, Now: func() time.Time { return now }}
	assert := func(v daemonproto.RunExpectation, reason string) {
		t.Helper()
		items := src.inspect(ctx, daemonproto.ReconcileRuntimeResult{Owner: reconcilefixture.Owner, Store: "store", Subject: "7", Runs: []daemonproto.RunExpectation{v}})
		if reason == "" && len(items) == 0 {
			return
		}
		if reason == "" || len(items) != 1 || items[0].Reason != reason || items[0].RunID != v.RunID || items[0].Remedy != v.Remedies[reason] {
			t.Fatalf("want %q on %s, got %+v", reason, v.RunID, items)
		}
	}
	required := true
	local := daemonproto.RunExpectation{RunID: g.Run.RunID, Attempt: g.Run.Attempt, Generation: g.Run.Lease.Generation, ExecutionID: g.OwnerID, Placement: "adhoc", Mode: string(executor.ExecutionLegacy), Authority: "journal", Phase: "in_flight", LeaseRequired: &required, Remedies: map[string]*result.Remedy{"lease_expired": {Command: "sample inspect local", RequiredAuthority: "operator"}}}
	assert(local, "lease_expired")
	next, err := store.Renew(ctx, g)
	check(err)
	if !next.ExpiresAt.After(now) {
		t.Fatal("renewal did not advance expiry")
	}
	assert(local, "")
	parked := reconcilefixture.Pool(t, journal, root, "park", "parked")
	assert(parked, "run_parked")
	settling := reconcilefixture.Pool(t, journal, root, "settlement", "settling")
	assert(settling, "terminal_unconfirmed")
	settling.Settlement = "confirmed"
	assert(settling, "")
	parked.Park.Store = "foreign"
	assert(parked, unknown)
	pool := reconcilefixture.Pool(t, journal, root, "pool", "in_flight")
	assert(pool, "lease_expired")
	pool.Phase = "settling"
	pool.Settlement = "outstanding"
	pool.PoolLease = ""
	*pool.LeaseRequired = false
	assert(pool, unknown)
	pool.Settlement = ""
	pool.Phase = "in_flight"
	*pool.LeaseRequired = true
	pool.PoolLease = "live"
	assert(pool, "")
	pool.PoolLease = "missing"
	assert(pool, "lease_missing")
	pool.PoolLease = "fenced"
	assert(pool, "lease_fenced")
	pool.Generation = "stale"
	assert(pool, unknown)
	pool.PoolLease = ""
	pool.Phase = "expected"
	pool.RunID = "absent"
	*pool.LeaseRequired = false
	assert(pool, "run_missing")
	src.Root = filepath.Join(base, "cold")
	check(os.MkdirAll(filepath.Dir(src.JournalPath()), 0700))
	assert(local, unknown)
	assert(pool, unknown)
	if _, err := os.Stat(src.JournalPath()); !os.IsNotExist(err) {
		t.Fatalf("cold read created a store: %v", err)
	}
}
