package daemoncontract_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"

	_ "modernc.org/sqlite"
)

// runFullDaemonBoot replays the exact plugin registration sequence
// cmd/weft-local/main.go performs at boot (before the stdio handshake) so the
// tests exercise a real "quest-only boot": every bridge is registered
// unconditionally, and the host decides ownership only AFTER the handshake.
// A quest-only boot must therefore register all of these handlers WITHOUT
// opening the local SQLite store — the store belongs to whichever plugin wins
// the storage component, which in a quest-only boot is not weft-local.
func runFullDaemonBoot(t *testing.T, p *weftlocal.Plugin) *pluginserver.Registry {
	t.Helper()
	r := pluginserver.NewRegistry()

	// Tool / gate / workflow / docs bridges (main.go:65-68).
	pluginserver.RegisterPluginHandlers(r, p)
	pluginserver.RegisterGateHandlers(r, p)
	pluginserver.RegisterWorkflowHandlers(r, p)
	pluginserver.RegisterDocsSkillsDaemonHandlers(r)

	// Storage + daemon bridges (main.go:89-170). The fallible ones must not
	// error at registration for a quest-only boot against a foreign DB — a
	// registration-time error here means a bridge opened the store eagerly.
	if _, err := pluginserver.RegisterStorageHandlers(r, p); err != nil {
		t.Fatalf("RegisterStorageHandlers at boot: %v", err)
	}
	pluginserver.RegisterDaemonWorkerHandlers(r, p)
	if _, err := pluginserver.RegisterDaemonLockHandlers(r, p); err != nil {
		t.Fatalf("RegisterDaemonLockHandlers at boot: %v", err)
	}
	pluginserver.RegisterDaemonCostHandlers(r, p)
	pluginserver.RegisterDaemonRetryHandlers(r, p)
	pluginserver.RegisterDaemonPromptHandlers(r, p)
	if _, err := pluginserver.RegisterDaemonSchedulerHandlers(r, p); err != nil {
		t.Fatalf("RegisterDaemonSchedulerHandlers at boot: %v", err)
	}
	if _, err := pluginserver.RegisterDaemonDispatchHandlers(r, p); err != nil {
		t.Fatalf("RegisterDaemonDispatchHandlers at boot: %v", err)
	}
	if _, err := pluginserver.RegisterDaemonDispatchMCPHandlers(r, p); err != nil {
		t.Fatalf("RegisterDaemonDispatchMCPHandlers at boot: %v", err)
	}
	if _, err := pluginserver.RegisterDaemonLifecycleHandlers(r, p); err != nil {
		t.Fatalf("RegisterDaemonLifecycleHandlers at boot: %v", err)
	}
	return r
}

// assertStoreUnopened asserts the SQLite store at dbPath was neither opened nor
// migrated: SQLite in WAL mode creates the -wal/-shm sidecars on the first open,
// so their absence proves no connection was established.
func assertStoreUnopened(t *testing.T, dbPath string) {
	t.Helper()
	for _, sidecar := range []string{dbPath + "-wal", dbPath + "-shm"} {
		if _, err := os.Stat(sidecar); err == nil {
			t.Errorf("sidecar %s exists: the store was opened/migrated at handshake", filepath.Base(sidecar))
		} else if !os.IsNotExist(err) {
			t.Fatalf("stat %s: %v", sidecar, err)
		}
	}
}

// assertStoreOpened asserts the store at dbPath WAS opened (the -wal sidecar
// appeared), proving a storage-owning boot still resolves/migrates on use.
func assertStoreOpened(t *testing.T, dbPath string) {
	t.Helper()
	if _, err := os.Stat(dbPath + "-wal"); err != nil {
		t.Errorf("expected -wal sidecar after a storage call (store should be open): %v", err)
	}
}

// TestQuestOnlyBoot_NoStoreOpenAtHandshake is the acceptance test: a weft-local
// booted owning only `quest` (i.e. NOT the storage backend) must perform NO
// SQLite open/migration before the first quest call, even against a pre-existing
// FOREIGN .weft/weft.db. Running the full boot registration sequence must not
// open or migrate that store.
func TestQuestOnlyBoot_NoStoreOpenAtHandshake(t *testing.T) {
	dir := t.TempDir()
	dbPath := writeForeignWorkerDB(t, dir)

	// Drop the sidecars the seed left so their reappearance is an unambiguous
	// signal that the boot sequence opened the store.
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	plugin, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("weftlocal.New (lazy) must not fail at construction: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	_ = runFullDaemonBoot(t, plugin)

	// No quest (or any) call has been made yet: the foreign store must remain
	// untouched at handshake.
	assertStoreUnopened(t, dbPath)
}

// TestQuestOnlyBoot_CostSummaryStillWorksLazily proves the lazy cost path is
// functionally intact: with a healthy DB, the full boot opens nothing, but the
// FIRST costs_summary request resolves the aggregator, opens+migrates the store,
// and serves a result.
func TestQuestOnlyBoot_CostSummaryStillWorksLazily(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weft.db")
	// Seed presence without opening or migrating SQLite. The read under test
	// must still perform the first real open.
	if err := os.WriteFile(dbPath, nil, 0600); err != nil {
		t.Fatal(err)
	}

	plugin, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	r := runFullDaemonBoot(t, plugin)
	assertStoreUnopened(t, dbPath)

	params, err := json.Marshal(daemonproto.CostsSummaryParams{
		GroupBy:        "executor",
		SinceUnixNanos: time.Now().Add(-time.Hour).UnixNano(),
	})
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	resultBytes, err := r.HandleRequest(context.Background(), "req-cost", daemonproto.ComponentDaemon, daemonproto.MethodCostsSummary, params)
	if err != nil {
		t.Fatalf("costs_summary against a healthy DB failed: %v", err)
	}
	var result daemonproto.CostsSummaryResult
	if err := json.Unmarshal(resultBytes, &result); err != nil {
		t.Fatalf("unmarshal costs_summary result: %v", err)
	}
	if result.GroupBy != "executor" {
		t.Fatalf("GroupBy = %q, want executor", result.GroupBy)
	}
	// The first cost call must have opened the store on demand.
	assertStoreOpened(t, dbPath)
}

// TestQuestOnlyBoot_StorageOwningBootStillOpensAndMigrates is the folded
// plan-review LOW regression: the lazy-cost change must NOT regress a
// storage-owning boot. With a healthy DB, the full boot opens nothing, but a
// storage call still resolves/opens/migrates and serves correctly — identical
// to the pre-change behavior (the store was already lazy for storage ops).
func TestQuestOnlyBoot_StorageOwningBootStillOpensAndMigrates(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "weft.db")
	// Seed presence without opening or migrating SQLite. The read under test
	// must still perform the first real open.
	if err := os.WriteFile(dbPath, nil, 0600); err != nil {
		t.Fatal(err)
	}

	plugin, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(dir))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	_ = runFullDaemonBoot(t, plugin)
	assertStoreUnopened(t, dbPath)

	// A storage call on a storage-owning boot opens+migrates+serves as before.
	if _, err := plugin.Store().ListProjects(context.Background(), storage.ProjectFilter{}); err != nil {
		t.Fatalf("ListProjects on a storage-owning boot failed: %v", err)
	}
	assertStoreOpened(t, dbPath)
}
