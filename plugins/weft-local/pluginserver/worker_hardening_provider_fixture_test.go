package pluginserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/fixturephase"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	manifestplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Setup only: the behavioral verdict belongs to the recovery owner companion
// while eight actual worker controllers remain live on this same store file.
func TestWorkerHardeningRecoverySetup(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_ACTIVE") != "1" {
		t.Skip("private recovery setup")
	}
	root := hardeningProviderBootstrap(t)
	p, err := weftlocal.New(filepath.Join(root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	b, err := hardeningProviderBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	redispatchRaceMustCall(t, b.handleRegister, hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{WorkerID: "recovery-custodian", Engines: []string{"engine-held"}, MaxParallel: 1, Labels: map[string]string{coreworker.ProjectRootLabel: root}}})
	host, err := procidentity.ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw := redispatchRaceMustCall(t, b.handleLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: host, RunContractVersion: hostproto.RunContractVersion})
	var lease daemonproto.WorkerLeaseResult
	if err := json.Unmarshal(raw, &lease); err != nil {
		t.Fatal(err)
	}
	target, err := hardeningReadFile(filepath.Join(root, "recovery-task.txt"))
	if err != nil || lease.TaskID == "" || lease.TaskID != string(target) {
		t.Fatal("recovery setup acquired the wrong row", err)
	}
	binding := executor.LeaseBinding{TaskID: lease.TaskID, ExecutionID: lease.ExecutionID, Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, Run: lease.Run}
	record := daemonproto.WorkerProcessRecordParams{Version: 1, Binding: binding, Host: host, Record: daemonproto.ProcessLaunchRecord{Nonce: "recovery-launch", Phase: "launch_pending"}}
	redispatchRaceMustCall(t, b.handleProcessRecord, record)
	zero := uint64(0)
	record.Record = daemonproto.ProcessLaunchRecord{Nonce: "recovery-launch", Phase: "finished", Evidence: &execproc.ProcessEvidence{Nonce: "recovery-launch", NotStarted: true, DrainKnown: true}, Uncertainty: "none", OutageCount: &zero}
	redispatchRaceMustCall(t, b.handleProcessRecord, record)
	drain := daemonproto.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*record.Record.Evidence}}
	redispatchRaceMustCall(t, b.handleFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: redispatchRaceBinding(lease), LeaseToken: lease.LeaseToken, Reason: "EXECUTION_TIMEOUT", ProcessDrain: &drain})
	raw = redispatchRaceMustCall(t, b.handleWorkerList, hostproto.WorkerListParams{IncludeProcessDrains: true, IncludeProcessRecovery: true})
	listed, err := hostproto.DecodeWorkerListResultForRecovery(raw)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, w := range listed.Workers {
		for _, h := range w.ProcessDrains {
			if h.Recovery == nil || len(h.Recovery.Launches) != 1 || h.Recovery.Launches[0].Phase != "finished" {
				t.Fatal("recovery setup lost frozen launch inventory")
			}
			count++
		}
	}
	if count != 1 {
		t.Fatal("recovery setup did not retain exactly one capacity slot")
	}
	holds, err := hardeningRecoveryHolds(t, b.store)
	if err != nil || len(holds) != 1 || holds[0].Recovery == nil {
		t.Fatal("setup hold identity unavailable", err)
	}
	h := holds[0]
	original, err := json.Marshal(map[string]any{"hold_id": h.ID, "revision": h.Revision, "digest": h.Recovery.Digest, "generation": h.Lease.Generation, "retirement_generation": h.RetirementGeneration, "task_id": h.TaskID, "execution_id": h.ExecutionID, "run_id": h.RunID, "attempt": h.Attempt})
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Join(root, "recovery-original.json"), original, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log("setup-only: real fail retained frozen recovery inventory; provider exits before restart")
}

const hardeningLeaseTTL = fixturephase.LeaseTTL

// The snapshot builder binds this variable to an extracted copy of the actual
// registrar with fixture decorators for backend construction, registration,
// renewal fault injection and pulse writes.
// Ordinary package tests cannot accidentally activate the undecorated server.
var hardeningRegister = RegisterDaemonWorkerHandlers
var hardeningRegistrarBound bool
var hardeningBackendOverride *daemonWorkerBackend

func hardeningProviderBackend(p *weftlocal.Plugin) (*daemonWorkerBackend, error) {
	if hardeningBackendOverride != nil {
		return hardeningBackendOverride, nil
	}
	b, err := newTestDaemonWorkerBackend(p)
	if err != nil {
		return nil, err
	}
	b.buildBinding = func(id, root string, engines []string, old *workerBinding) (*workerBinding, error) {
		fixed, err := b.buildWorkerBinding(id, root, engines, old)
		if err != nil {
			return nil, err
		}
		now := func() time.Time {
			path := os.Getenv("GO_WORKER_HARDENING_CLOCK")
			if path == "" {
				return time.Now()
			}
			data, err := hardeningReadFile(filepath.Clean(path))
			if os.IsNotExist(err) {
				return time.Now()
			}
			if err != nil {
				panic("private native clock unreadable")
			}
			var at time.Time
			if json.Unmarshal(data, &at) != nil || at.IsZero() {
				panic("private native clock invalid")
			}
			return at
		}
		if err := fixed.leaser.ConfigureLeaseClock(hardeningLeaseTTL, now); err != nil {
			return nil, err
		}
		return fixed, nil
	}
	return b, nil
}
func TestWorkerHardeningNativeProviderFixture(t *testing.T) {
	if os.Getenv("GO_WORKER_HARDENING_PROVIDER_ACTIVE") != "1" {
		t.Skip("private capstone provider")
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" || !hardeningRegistrarBound {
		t.Fatal("provider requires isolated, source-bound bootstrap")
	}
	root := hardeningProviderBootstrap(t)
	if root == "" {
		t.Fatal("missing private project")
	}
	store, err := sqlite.New(filepath.Join(root, ".weft", "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	store.DB().SetMaxOpenConns(1)
	var sequence int
	var schema, file string
	if err := store.DB().QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&sequence, &schema, &file); err != nil {
		t.Fatal(err)
	}
	if schema != "main" || filepath.Clean(file) != filepath.Join(root, ".weft", "sdlc.db") {
		t.Fatal("native fixture opened another store file")
	}

	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	components := []string{}
	add := func(v []string) { components = MergeComponents(components, v) }
	add(RegisterPluginHandlers(registry, p))
	add(RegisterGateHandlers(registry, p))
	add(RegisterWorkflowHandlers(registry, p))
	add(RegisterDocsSkillsDaemonHandlers(registry))
	add(hardeningRegister(registry, p))
	for _, register := range []func(*Registry, *weftlocal.Plugin) ([]string, error){RegisterStorageHandlers, RegisterDaemonLockHandlers, RegisterDaemonSchedulerHandlers, RegisterDaemonDispatchHandlers, RegisterDaemonDispatchMCPHandlers, RegisterDaemonLifecycleHandlers} {
		v, err := register(registry, p)
		if err != nil {
			t.Fatal(err)
		}
		add(v)
	}
	add(RegisterDaemonCostHandlers(registry, p))
	add(RegisterDaemonRetryHandlers(registry, p))
	add(RegisterDaemonPromptHandlers(registry, p))
	add(RegisterTaskAdhocHandlers(registry, p))
	canonical := NewRegistry()
	RegisterDaemonWorkerHandlers(canonical, p)
	for key := range canonical.handlers {
		if registry.handlers[key] == nil {
			t.Fatalf("native registrar method missing: %s", key.Method)
		}
	}
	// Keep imports used by the extracted production registrar in this test file.
	_ = hostproto.ComponentDaemon
	_ = daemonproto.CapabilityProcessDrainHold
	manifest, err := manifestplugin.ParseManifest(weftlocal.ManifestYAML)
	if err != nil {
		t.Fatal(err)
	}
	err = NewServer(manifest.Name, manifest.Version, components, registry).Serve(t.Context(), os.Stdin, os.Stdout)
	closeErr := p.Close()
	if err != nil || closeErr != nil {
		fmt.Fprintln(os.Stderr, "native provider failed", err, closeErr)
		os.Exit(1)
	}
	os.Exit(0)
}

// hardeningProviderBootstrap returns the project root rebuilt from the private
// temporary base and the checked local remainder, so callers use the confined
// path and never read the raw environment value again.
func hardeningProviderBootstrap(t *testing.T) string {
	t.Helper()
	temporary := os.TempDir()
	canonical, err := filepath.EvalSymlinks(temporary)
	if err != nil {
		t.Fatal(err)
	}
	root := ""
	for _, key := range []string{"HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_PROJECT_ROOT"} {
		confined := ""
		for _, base := range []string{temporary, canonical} {
			relative, err := filepath.Rel(base, os.Getenv(key))
			if err == nil && relative != "." && filepath.IsLocal(relative) {
				confined = filepath.Join(base, relative)
			}
		}
		if confined == "" {
			t.Fatalf("%s is not a private temporary bootstrap path", key)
		}
		info, err := hardeningStat(confined)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("%s must be a private directory with mode 0700", key)
		}
		if key == "WEFT_PROJECT_ROOT" {
			root = confined
		}
	}
	if os.Getenv("GO_WEFT_TEST_ISOLATED") != "1" || os.Getenv("WEFT_HOME") != filepath.Join(os.Getenv("HOME"), ".weft") {
		t.Fatal("invalid isolated home bootstrap")
	}
	return root
}

// The parent supplies validated private fixture paths. Anchor each operation to
// its parent directory so the access cannot escape through a raced final link.
func hardeningReadFile(path string) ([]byte, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Content/result errors are authoritative; root close is cleanup only.
	return files.ReadFile(filepath.Base(path))
}

func hardeningWriteFile(path string, data []byte, mode os.FileMode) error {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }() // Preserve the write result; root close is cleanup only.
	return files.WriteFile(filepath.Base(path), data, mode)
}

func hardeningStat(path string) (os.FileInfo, error) {
	path = filepath.Clean(path)
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = files.Close() }() // Preserve the stat result; root close is cleanup only.
	return files.Stat(filepath.Base(path))
}

// Optional custody ports belong to the resolved transaction, not the lazy
// facade returned by a path-based plugin constructor.
func hardeningRecoveryHolds(t *testing.T, store storage.Store) ([]storage.ProcessHold, error) {
	t.Helper()
	var holds []storage.ProcessHold
	err := store.WithTx(t.Context(), func(tx storage.Store) error {
		reader, ok := tx.(storage.ProcessHoldReader)
		if !ok {
			return errors.New("native transactional hold reader unavailable")
		}
		var err error
		holds, err = reader.ListProcessHolds(t.Context())
		return err
	})
	return holds, err
}

// Instrument check only: no worker or process-host identity probe participates.
func TestWorkerHardeningRecoveryHoldReader(t *testing.T) {
	root := t.TempDir()
	p, err := weftlocal.New(filepath.Join(root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	holds, err := hardeningRecoveryHolds(t, p.Store())
	if err != nil || len(holds) != 0 {
		t.Fatal("lazy facade did not expose native transactional hold reader", err)
	}
}
