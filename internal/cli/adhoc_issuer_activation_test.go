//go:build unix

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func issuerFixtureInvoke(router *plugin.ComponentRouter) func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		response, err := router.RouteDaemon(plugin.WithPrivateDiagnostics(ctx), &plugin.Request{Type: plugin.TypeRequest, Component: "daemon", Method: method, Params: params, RequestID: "activation-proof"})
		if err != nil {
			return nil, err
		}
		return hostproto.DecodeDaemonResponse(method, response)
	}
}

func TestIssuerContextPretrustContractOnly(t *testing.T) {
	f := newIssuerProcessFixture(t, "pretrust", true)
	call := issuerFixtureInvoke(f.normalRouter(t))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	raw, err := call(ctx, daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		t.Fatal(err)
	}
	contract, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	if contract.SourceRoot != f.root || contract.Audience != issuerFixtureID || contract.ProviderNamespace != "fixture-namespace" || contract.StoreID != "fixture-store" || contract.ProviderPartition != "fixture-partition" {
		t.Fatal("contract lost full bound scope")
	}
	for _, method := range []string{daemonproto.MethodTaskAdhocInspect, daemonproto.MethodTaskAdhocAttach, daemonproto.MethodTaskAdhocScope, daemonproto.MethodTaskAdhocReserve, daemonproto.MethodTaskAdhocApply, daemonproto.MethodTaskAdhocRelease, daemonproto.MethodTaskAdhocCancel, "task_create"} {
		_, err := call(ctx, method, json.RawMessage(`{}`))
		var refusal *plugin.ProtocolError
		if !errors.As(err, &refusal) || refusal.ErrorKind() != "adhoc_reference_issuer_untrusted" {
			t.Fatalf("pre-trust provider did not return typed trust refusal for %s", method)
		}
	}
	before := issuerMethodRoster(t, f)
	raw, diagnostic, err := f.command(t, issuerFixtureID)
	if err != nil || len(diagnostic) != 0 {
		t.Fatal("contract-only pre-trust export failed")
	}
	assertIssuerOutputKeys(t, raw)
	after := issuerMethodRoster(t, f)
	if !bytes.Equal(after, append(append([]byte(nil), before...), []byte(daemonproto.MethodTaskAdhocContract+"\n")...)) {
		t.Fatal("export used a pre-trust-refused method instead of contract alone")
	}
	if _, err := readIssuerFixtureFile(f.trace + ".allowlist"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("export provisioned provider trust")
	}
}

// This control runs real preparation/submission and stops at the existing
// provisioner seam, AFTER durable enrollment. It invokes no Git and does not
// substitute for the complete managed-run test below.
func TestIssuerContextTasklessEnrollmentBeforeProvisioning(t *testing.T) {
	testIssuerTasklessActivation(t, false)
}

// This complete run uses the production managed-worktree runner and a fake
// engine, not an installed agent. It necessarily invokes Git in private fixtures.
func TestIssuerContextTasklessPretrustActivation(t *testing.T) {
	testIssuerTasklessActivation(t, true)
}

func TestIssuerContextTasklessActivationFlags(t *testing.T) {
	singleShotCommandFixture(t)
	root := t.TempDir()
	args := []string{"--placement", "adhoc", "--prompt", "intentional work", "--executor", "fixture", "--root", root, "--force"}
	if err := tasksDispatchCmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}
	params, err := dispatchParamsFromFlags(tasksDispatchCmd, nil)
	if err != nil || params.TaskID != "" || params.ProjectID != "" || params.Prompt != "intentional work" || params.Executor != "fixture" || params.Root != root || !params.Force || params.Workflow != "" || !foregroundPlacement(tasksDispatchCmd) {
		t.Fatal("documented activation flags did not select ordinary taskless ad hoc dispatch")
	}
}

func testIssuerTasklessActivation(t *testing.T, complete bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	f := newIssuerProcessFixture(t, "pretrust", false)
	engine := &cliFixtureEngine{}
	if complete {
		gitfixture.Init(t, f.root, gitfixture.InitOptions{Files: map[string]string{".gitignore": ".weft/\n", "result.txt": "initial\n"}})
	}
	call := issuerFixtureInvoke(f.normalRouter(t))
	boundary := errors.New("intentional activation provisioner boundary")
	adhoc := &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: runcomposition.Capabilities{Gates: &cliFixtureGate{}, Prompts: worker.DefaultPromptContextExtractor()}, GateNames: []string{"fixture_check"}, TaskOwner: issuerFixtureID, TaskCall: call, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }}
	if !complete {
		adhoc.Provisioner = func(string, runtimepath.Layout) (executor.Provisioner, error) { return nil, boundary }
	}
	service := dispatch.NewService(dispatch.Deps{ProjectRoot: f.root, Adhoc: adhoc})
	var first []byte
	for _, key := range []string{"activation-first", "activation-second"} {
		before := issuerMethodRoster(t, f)
		out, err := service.Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{AdmissionKey: key, Prompt: "intentional fixture work", Executor: "fixture", Root: f.root, Force: true}})
		if complete {
			if err != nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportComplete || out.Result == nil {
				t.Fatalf("taskless managed execution did not complete: %v", err)
			}
		} else if !errors.Is(err, boundary) {
			t.Fatalf("taskless dispatch did not reach post-enrollment boundary: %v", err)
		}
		if !bytes.Equal(before, issuerMethodRoster(t, f)) {
			t.Fatal("taskless run made a provider call")
		}
		f.cfg = assertIssuerActivationCommitted(t, f)
		raw, diagnostic, err := f.command(t, issuerFixtureID)
		if err != nil || len(diagnostic) != 0 {
			t.Fatal("export after taskless enrollment failed")
		}
		if first == nil {
			first = raw
		} else if !bytes.Equal(first, raw) {
			t.Fatal("second taskless run rotated issuer identity, epoch or key")
		}
		after := issuerMethodRoster(t, f)
		if !bytes.Equal(after, append(append([]byte(nil), before...), []byte(daemonproto.MethodTaskAdhocContract+"\n")...)) {
			t.Fatal("export queried inspect/attach/effects rather than only contract")
		}
	}
	if complete && engine.calls != 2 {
		t.Fatal("two distinct taskless executions did not reach the engine")
	}
	if !complete && engine.calls != 0 {
		t.Fatal("boundary control unexpectedly executed an engine")
	}
}

func issuerMethodRoster(t *testing.T, f issuerProcessFixture) []byte {
	t.Helper()
	raw, err := readIssuerFixtureFile(f.trace + ".methods")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertIssuerActivationCommitted(t *testing.T, f issuerProcessFixture) adhoclease.Config {
	t.Helper()
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.root, ".weft", "daemon.db")
	cfg, err := admissionstore.New(path).ExistingAdhocConfig(t.Context(), layout, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := readIssuerFixtureFile(filepath.Join(cfg.IssuerDirectory, "witness.json"))
	if err != nil {
		t.Fatal(err)
	}
	var witness struct {
		State  string          `json:"state"`
		Target json.RawMessage `json:"target"`
	}
	if json.Unmarshal(raw, &witness) != nil || witness.State != "committed" || len(witness.Target) != 0 {
		t.Fatal("taskless enrollment left an unfinished witness")
	}
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	public, err := reader.ReferenceBootstrapForKey(t.Context(), issuerFixtureID, "")
	closeErr := reader.Close()
	if err != nil || closeErr != nil {
		t.Fatal("taskless enrollment lacks a verified durable issuer")
	}
	for _, key := range public.Keys {
		private, err := readIssuerFixtureFile(filepath.Join(cfg.IssuerDirectory, key.IssuerEpoch+".key"))
		if err != nil || len(private) != 64 {
			t.Fatal("taskless enrollment lacks a durable private key")
		}
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := issuerTasklessStateError(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var epochs int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM adhoc_issuer_epochs`).Scan(&epochs); err != nil {
		t.Fatalf("issuer epoch count query failed: %v", err)
	}
	if epochs != 1 {
		t.Fatalf("issuer epoch count=%d; want 1", epochs)
	}
	files, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	_, storeErr := files.Stat(".weft/sdlc.db")
	closeErr = files.Close()
	if !errors.Is(storeErr, os.ErrNotExist) || closeErr != nil {
		t.Fatal("taskless activation created provider storage")
	}
	return cfg
}

func issuerTasklessStateError(ctx context.Context, db *sql.DB) error {
	// The host reporter persists lease acknowledgement, progress, gate audit
	// and terminal receipts in adhoc_operations even without a task. Permit
	// those only when attached to a taskless host grant. Provider coordination
	// must still leave no binding, signed reference or task-bearing row.
	for _, query := range []string{
		`SELECT count(*) FROM adhoc_task_bindings`,
		`SELECT count(*) FROM adhoc_issued_references`,
		`SELECT count(*) FROM adhoc_grants WHERE COALESCE(task_ref,'')<>''`,
		`SELECT count(*) FROM adhoc_operations o LEFT JOIN adhoc_grants g ON g.lease_token=o.lease_token WHERE g.lease_token IS NULL OR COALESCE(g.task_ref,'')<>''`,
	} {
		var count int
		if err := db.QueryRowContext(ctx, query).Scan(&count); err != nil {
			return fmt.Errorf("taskless state query %q failed: %w", query, err)
		}
		if count != 0 {
			return fmt.Errorf("taskless state query %q returned count=%d; want 0", query, count)
		}
	}
	return nil
}

func TestIssuerContextTasklessHostReceiptsAreNotTaskCoordination(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newIssuerProcessFixture(t, "pretrust", true, base)
	authority, err := adhoclease.Open(t.Context(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := authority.Close(); err != nil {
			t.Error(err)
		}
	})
	reporter := authority.NewReporter(f.grant, nil)
	ctx := executor.WithLeaseBinding(t.Context(), f.grant.Binding())
	for _, report := range []func() error{
		func() error { return reporter.AckTask(ctx, f.grant.Run.Lease.Token) },
		func() error { return reporter.Progress(ctx, f.grant.Run.Lease.Token, 50, "fixture work") },
		func() error {
			return reporter.RecordGateEvaluation(ctx, executor.GateEvaluationRecord{GateName: "fixture_check", Passed: true})
		},
		func() error {
			return reporter.Complete(ctx, f.grant.Run.Lease.Token, executor.RunResult{Success: true})
		},
	} {
		if err := report(); err != nil {
			t.Fatal(err)
		}
	}
	if err := authority.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(f.cfg.Path, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var count int
	const query = `SELECT count(*) FROM adhoc_operations WHERE state='confirmed' AND kind IN ('lease_ack','progress','gate_evaluation','complete')`
	if err := db.QueryRowContext(t.Context(), query).Scan(&count); err != nil {
		t.Fatalf("host receipt query %q failed: %v", query, err)
	}
	if count != 4 {
		t.Fatalf("host receipt count=%d; want 4", count)
	}
	if err := issuerTasklessStateError(t.Context(), db); err != nil {
		t.Fatal(err)
	}
}

func TestIssuerContextTasklessStateGuardRejectsTaskRows(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newIssuerProcessFixture(t, "pretrust", true, base)
	authority, err := adhoclease.Open(t.Context(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := authority.Close(); err != nil {
			t.Error(err)
		}
	})
	journal := admissionstore.New(f.cfg.Path)
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "task-bearing-negative", Digest: "fixture-digest", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return "task-bearing-negative-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := authority.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: f.root, TaskRef: "fixture-task", TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(f.cfg.Path, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	err = issuerTasklessStateError(t.Context(), db)
	if err == nil || !strings.Contains(err.Error(), "FROM adhoc_grants") || !strings.Contains(err.Error(), "returned count=1") {
		t.Fatalf("task-bearing grant was not detected precisely: %v", err)
	}
	if _, err := authority.RequestTaskBinding(t.Context(), grant, issuerFixtureID, "fixture-store", "fixture-actor"); err != nil {
		t.Fatal(err)
	}
	err = issuerTasklessStateError(t.Context(), db)
	if err == nil || !strings.Contains(err.Error(), "FROM adhoc_task_bindings") || !strings.Contains(err.Error(), "returned count=1") {
		t.Fatalf("task binding was not detected precisely: %v", err)
	}
}

func TestIssuerContextTasklessStateGuardReportsQueryErrors(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	err = issuerTasklessStateError(t.Context(), db)
	if err == nil || !strings.Contains(err.Error(), `query "SELECT count(*) FROM adhoc_task_bindings" failed:`) || strings.Contains(err.Error(), "returned count=") {
		t.Fatalf("query error was not distinguished from a nonzero count: %v", err)
	}
}
