//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

// retainedBindingHarness wires a dispatch fixture whose provider loses the
// reserve transport after the host issues its reference, leaving an unresolved
// task binding without launching the engine or claiming a provider reservation.
type retainedBindingHarness struct {
	root         string
	engine       *cliFixtureEngine
	adhoc        *dispatch.AdhocDeps
	deps         mcp.DaemonToolDeps
	reserveCalls *int
}

func newRetainedBindingHarness(t *testing.T) retainedBindingHarness {
	t.Helper()
	root, engine, _, a, deps := cliWorkflowFixture(t)
	scope := daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "ns", StoreID: "store", ProviderPartition: "partition", SourceRoot: root}
	reserveCalls := 0
	provider := adhocpolicy.New(scope, func(_ context.Context, p daemonproto.AdhocEffectParams) (string, error) {
		if p.Operation.Kind == "reserve" {
			reserveCalls++
		}
		return "active", nil
	})
	a.TaskOwner = "fixture"
	a.ReferenceBootstrap = func(ctx context.Context, s *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return s.ReferenceBootstrap(ctx, a.TaskOwner)
	}
	// The task carrier publishes the contract for the dispatch source root. The
	// reserve RPC loses its transport after issuance, and inspect/cancel are
	// unreachable, so the first dispatch retains the unresolved binding.
	a.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		switch method {
		case daemonproto.MethodTaskAdhocContract:
			source := a.SourceRoot
			if source == "" {
				source = root
			}
			contract := daemonproto.NewAdhocContractResult(scope, strings.Repeat("A", 43))
			contract.SourceRoot = source
			return json.Marshal(contract)
		case daemonproto.MethodTaskAdhocReserve, daemonproto.MethodTaskAdhocInspect, daemonproto.MethodTaskAdhocCancel:
			return nil, errors.New("fixture provider transport lost")
		}
		return provider.Call(ctx, method, raw)
	}
	policy := clifixture.DiagnosticPolicy{}
	deps.DispatchDeps = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}
	deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}
	deps.WorkflowStartStateResolver = policy
	installCLIFixtureTool(t, deps)
	return retainedBindingHarness{root: root, engine: engine, adhoc: a, deps: deps, reserveCalls: &reserveCalls}
}

// TestDispatchRetainedTaskBindingRefusesBeforeEffects dispatches a task whose
// earlier run retained an unresolved binding. The redispatch must refuse with
// the typed fields, before Acquire mints any grant, run, binding or claim.
func TestDispatchRetainedTaskBindingRefusesBeforeEffects(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			h := newRetainedBindingHarness(t)

			args := []string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "cli-fixture", "--root", h.root}
			if format == "json" {
				args = append(args, "--output-format", "json")
			}

			// The first dispatch loses the reserve transport after issuance, so its
			// cleanup retains the unresolved binding.
			var firstOut bytes.Buffer
			tasksDispatchCmd.SetOut(&firstOut)
			tasksDispatchCmd.SetArgs(args)
			if err := tasksDispatchCmd.Execute(); err == nil {
				t.Fatalf("first dispatch unexpectedly succeeded:\n%s", &firstOut)
			}
			db, err := sql.Open("sqlite", filepath.Join(h.root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var bindingID, retainedRun string
			if err := db.QueryRow(`SELECT b.binding_id,g.run_id FROM adhoc_task_bindings b JOIN adhoc_grants g USING(lease_token) WHERE b.phase<>'closed'`).Scan(&bindingID, &retainedRun); err != nil {
				t.Fatalf("first dispatch did not retain a binding: %v\n%s", err, &firstOut)
			}
			if h.engine.Calls != 0 || *h.reserveCalls != 0 {
				t.Fatalf("first dispatch launched engine or reserve: engine=%d reserve=%d", h.engine.Calls, *h.reserveCalls)
			}
			before := adhocTableCounts(t, db)

			var out bytes.Buffer
			tasksDispatchCmd.SetOut(&out)
			tasksDispatchCmd.SetArgs(args)
			err = tasksDispatchCmd.Execute()
			var exit *cli.DispatchExitError
			if !errors.As(err, &exit) || exit.Code != 2 {
				t.Fatalf("redispatch err=%v output=%s", err, &out)
			}
			shown := out.String()
			for _, want := range []string{
				"adhoc_task_binding_retained",
				bindingID,
				retainedRun,
				"recover-binding " + bindingID,
				"--expected-record",
				"--reason",
			} {
				if !strings.Contains(shown, want) {
					t.Errorf("refusal output missing %q:\n%s", want, shown)
				}
			}
			if strings.Contains(shown, "UNIQUE constraint") || strings.Contains(shown, "constraint failed") {
				t.Errorf("refusal leaked raw SQLite text:\n%s", shown)
			}
			if format == "json" {
				var summary struct {
					ErrorKind string         `json:"error_kind"`
					NextStep  string         `json:"next_step"`
					Details   map[string]any `json:"details"`
				}
				if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
					t.Fatalf("invalid json: %v\n%s", err, &out)
				}
				if summary.ErrorKind != adhoclease.ErrorKindTaskBindingRetained ||
					summary.Details["binding_id"] != bindingID || summary.Details["run_id"] != retainedRun {
					t.Fatalf("typed fields missing: %+v", summary)
				}
				command, _ := summary.Details["recover_binding_command"].(string)
				if !strings.Contains(command, "recover-binding "+bindingID) || !strings.Contains(summary.NextStep, "recover-binding "+bindingID) {
					t.Fatalf("refusal lost recovery command: details=%q next_step=%q", command, summary.NextStep)
				}
			}

			if after := adhocTableCounts(t, db); after != before {
				t.Fatalf("refused attempt changed adhoc state: before=%v after=%v", before, after)
			}
			if h.engine.Calls != 0 || *h.reserveCalls != 0 {
				t.Fatalf("refused attempt launched engine or claim: engine=%d reserve=%d", h.engine.Calls, *h.reserveCalls)
			}
		})
	}
}

// TestDispatchRetainedTaskBindingRefusesAcrossLinkedWorktrees pins the
// store-wide scope of adhoc_task_bindings_unresolved_task: a binding left under
// source root A must refuse a redispatch from a linked worktree whose source
// root B shares A's daemon.db, before Acquire mints any grant or run, and the
// recovery command must name A rather than B.
func TestDispatchRetainedTaskBindingRefusesAcrossLinkedWorktrees(t *testing.T) {
	h := newRetainedBindingHarness(t)

	// A linked worktree of the same repository: distinct canonical source,
	// shared store. Removing the checked-out .weft makes adhocstate.Resolve
	// treat it as a linked worktree of the main project instead of a separate
	// project root.
	linkedPath := filepath.Join(filepath.Dir(h.root), "linked-"+filepath.Base(h.root))
	clifixture.Git(t, h.root, "worktree", "add", "--detach", linkedPath, "HEAD")
	if err := os.RemoveAll(filepath.Join(linkedPath, ".weft")); err != nil {
		t.Fatal(err)
	}
	linkedRoot, err := filepath.EvalSymlinks(linkedPath)
	if err != nil {
		t.Fatal(err)
	}
	if linkedRoot == h.root {
		t.Fatalf("linked worktree resolved to the origin root %q", linkedRoot)
	}

	// The first dispatch runs from the origin root A and retains a binding.
	mainArgs := []string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "cli-fixture", "--root", h.root}
	var firstOut bytes.Buffer
	tasksDispatchCmd.SetOut(&firstOut)
	tasksDispatchCmd.SetArgs(mainArgs)
	if err := tasksDispatchCmd.Execute(); err == nil {
		t.Fatalf("first dispatch unexpectedly succeeded:\n%s", &firstOut)
	}
	db, err := sql.Open("sqlite", filepath.Join(h.root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var bindingID, retainedRun string
	if err := db.QueryRow(`SELECT b.binding_id,g.run_id FROM adhoc_task_bindings b JOIN adhoc_grants g USING(lease_token) WHERE b.phase<>'closed'`).Scan(&bindingID, &retainedRun); err != nil {
		t.Fatalf("first dispatch did not retain a binding: %v\n%s", err, &firstOut)
	}
	before := adhocTableCounts(t, db)

	// The redispatch comes from the linked worktree B, so the dispatch source
	// differs while the run-state store stays A's daemon.db.
	h.adhoc.SourceRoot = linkedRoot
	var out bytes.Buffer
	tasksDispatchCmd.SetOut(&out)
	tasksDispatchCmd.SetArgs([]string{"task", "--placement", "adhoc", "--executor", "fixture", "--workflow", "cli-fixture", "--root", linkedRoot})
	err = tasksDispatchCmd.Execute()
	var exit *cli.DispatchExitError
	if !errors.As(err, &exit) || exit.Code != 2 {
		t.Fatalf("linked redispatch err=%v output=%s", err, &out)
	}
	shown := out.String()
	for _, want := range []string{
		adhoclease.ErrorKindTaskBindingRetained,
		bindingID,
		retainedRun,
		"--root " + h.root,
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("linked refusal output missing %q:\n%s", want, shown)
		}
	}
	if strings.Contains(shown, "--root "+linkedRoot) {
		t.Errorf("linked refusal named the caller's root %q instead of the originating root:\n%s", linkedRoot, shown)
	}
	if strings.Contains(shown, "UNIQUE constraint") || strings.Contains(shown, "constraint failed") {
		t.Errorf("linked refusal leaked raw SQLite text:\n%s", shown)
	}
	if after := adhocTableCounts(t, db); after != before {
		t.Fatalf("refused linked attempt changed adhoc state: before=%v after=%v", before, after)
	}
	if h.engine.Calls != 0 || *h.reserveCalls != 0 {
		t.Fatalf("refused linked attempt launched engine or claim: engine=%d reserve=%d", h.engine.Calls, *h.reserveCalls)
	}
}

// adhocTableCounts snapshots the rows a fresh dispatch would create: grant, run
// epoch, task binding, operation and execution drain.
func adhocTableCounts(t *testing.T, db *sql.DB) [5]int {
	t.Helper()
	var counts [5]int
	for i, query := range []string{
		`SELECT count(*) FROM adhoc_grants`,
		`SELECT count(*) FROM adhoc_run_epochs`,
		`SELECT count(*) FROM adhoc_task_bindings`,
		`SELECT count(*) FROM adhoc_operations`,
		`SELECT count(*) FROM adhoc_execution_drains`,
	} {
		if err := db.QueryRow(query).Scan(&counts[i]); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}
