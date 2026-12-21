package daemoncontract_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/gates/verification"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

const landQueueWorkflow = `process:
  name: fixture
  version: "1.0"
states:
  - name: todo
  - name: completed
    terminal: true
    terminal_kind: success
initial: todo
transitions:
  - from: todo
    to: [completed]
gate_bindings:
  - transition: {from: todo, to: completed}
    gate: verification
    auto: true
gates:
  verification: {}
verification:
  commands:
    - ["/bin/sh", "./check.sh"]
`

type landQueueFixture struct {
	*gitLandFixture
	marker      string
	initial     string
	manifest    landqueue.Manifest
	coordinator landqueue.Coordinator
}

func newLandQueueFixture(t *testing.T, scenario string) *landQueueFixture {
	t.Helper()
	f := &landQueueFixture{gitLandFixture: newGitLandRepository(t)}
	config := landQueueWorkflow
	if scenario == "environment" {
		config += "  environment: {tools: {make: {exact: '4.3'}}}\n"
	}
	if strings.HasPrefix(scenario, "prefix") {
		config = strings.Split(config, "  commands:")[0] + "  go_test: [go, test]\n  environment: {tools: {go: {exact: go1.2.3}}}\n"
		if scenario == "prefix-isolated" {
			config = strings.Replace(config, "tools:", "required: [GOTMPDIR], tools:", 1)
		}
		f.write("go.mod", "module fixture\n")
	}
	f.write(".weft/process.yaml", config)
	f.write(".gitignore", ".weft/*.db*\n")
	f.write("check.sh", "test ! -f incompatible || test ! -f alpha\n")
	if scenario == "environment" {
		f.marker = filepath.Join(t.TempDir(), "observed")
		f.write("check.sh", "echo ran >> '"+f.marker+"'\n")
	}
	f.write("shared", "base\n")
	f.commit("base")
	base := f.git(f.root, "rev-parse", "HEAD")
	var items []landqueue.Item
	for _, name := range []string{"alpha", "beta", "gamma"} {
		ref := "result-" + name
		f.git(f.root, "checkout", "-qb", ref, base)
		f.write(name, name+"\n")
		if strings.HasPrefix(scenario, "prefix") {
			f.write(name+".go", "package fixture\n")
		}
		if scenario == "conflict" && name != "gamma" {
			f.write("shared", name+"\n")
		}
		f.commit(name)
		items = append(items, landqueue.Item{Key: name, Run: &landqueue.RunReference{ID: "run-" + name, Attempt: 1},
			Source: wire.GitLandSource{Repository: filepath.Join(f.root, ".git"), Ref: "refs/heads/" + ref, BaseOID: base,
				HeadOID: f.git(f.root, "rev-parse", "HEAD")}})
	}
	f.git(f.root, "checkout", "-qb", "seed", base)
	f.write("target-only", "seed\n")
	if scenario == "red" {
		f.write("incompatible", "new input\n")
	}
	f.commit("initial target")
	f.initial = f.git(f.root, "rev-parse", "HEAD")
	f.git(f.root, "push", "-q", f.remote, "HEAD:"+landTargetRef)
	if scenario == "move" {
		f.write("concurrent", "other writer\n")
		f.commit("concurrent update")
		f.competing = f.git(f.root, "rev-parse", "HEAD")
		f.git(f.root, "push", "-q", f.remote, "HEAD:refs/heads/competing")
	}
	f.git(f.root, "checkout", "-q", "operator")
	f.scope = wire.GitLandScope{Project: f.root, Repository: f.remote, TargetRef: landTargetRef}
	f.manifest = landqueue.Manifest{Version: 1, Scope: f.scope, GitProvider: "weft-local", VerificationProvider: "weft-local", Items: items}
	f.configureCoordinator(scenario)
	return f
}

func (f *landQueueFixture) write(name, data string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *landQueueFixture) commit(message string) {
	f.t.Helper()
	f.git(f.root, "add", "-A")
	f.git(f.root, "commit", "-qm", message)
}

type queueEngineEvidence map[string]landqueue.EngineEvidence

func (r queueEngineEvidence) Engine(_ context.Context, item landqueue.Item) (landqueue.EngineEvidence, error) {
	return r[item.Key], nil
}

func (f *landQueueFixture) configureCoordinator(scenario string) {
	f.t.Helper()
	ctx := f.t.Context()
	p, err := weftlocal.New(filepath.Join(f.t.TempDir(), "sdlc.db"), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(runtimepath.Capture()))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		if err := p.Close(); err != nil {
			f.t.Error(err)
		}
	})
	project, err := p.Store().CreateProject(ctx, model.CreateProject{Name: "Landing fixture"})
	if err != nil {
		f.t.Fatal(err)
	}
	storeID, err := sqlite.AdhocStoreID(ctx, p.Store())
	if err != nil {
		f.t.Fatal(err)
	}
	engine := make(queueEngineEvidence)
	for i := range f.manifest.Items {
		item := &f.manifest.Items[i]
		task, err := p.Store().CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: item.Key})
		if err != nil {
			f.t.Fatal(err)
		}
		e := fixtureIndependentReview(f.t, f.root, item.Source.BaseOID, item.Source.HeadOID, project.ID)
		row, err := p.Store().CreateReviewResult(ctx, fixtureReviewRow(f.t, task.ID, model.ReviewVerdictApproved, e))
		if err != nil {
			f.t.Fatal(err)
		}
		item.ReviewRef = row.ID
		receipt := "completion-" + item.Key
		engine[item.Key] = landqueue.EngineEvidence{Source: item.Source, Reference: receipt,
			Run: wire.LandRunEvidence{RunID: item.Run.ID, Attempt: 1, ReceiptRef: receipt, Actor: "author",
				OwnerScope: &wire.AdhocEffectScope{Audience: "weft-local", ProviderNamespace: "local:" + storeID, ProviderPartition: "local",
					StoreID: storeID, TaskRef: task.ID, SourceRoot: f.root, TaskLifetime: "fixture-task", TaskGeneration: "1"}},
		}
	}
	registry := pluginserver.NewRegistry()
	if _, err := pluginserver.RegisterStdioHandlers(registry, p, nil); err != nil {
		f.t.Fatal(err)
	}
	router := landReviewRouter(f.t, registry, "storage", "gates", wire.ComponentGitHost)
	git := landqueue.GitClient{Router: router, CleanupRouter: router}
	f.coordinator = landqueue.Coordinator{
		Git: git, Verifier: landqueue.VerificationClient{Router: router, StatusRouter: router, Gates: []string{"verification"}},
		Identity: landqueue.Identity{Git: "weft-local", Verification: "weft-local"},
		Ports: landqueue.Ports{
			Admit:  landqueue.AdmissionPolicy{Resolver: engine, Review: landqueue.AdmissionClient{Router: router, Scope: f.scope}.Review}.Admit,
			Settle: landqueue.SettlementClient{Router: router}.Settle,
		},
	}
	switch scenario {
	case "move":
		f.coordinator.Git = targetMovedBeforeApply{Git: git, fixture: f}
	case "mismatch":
		f.coordinator.Git = mismatchedTreeReadback{Git: git, tree: f.git(f.remote, "rev-parse", f.initial+"^{tree}")}
	}
}

type targetMovedBeforeApply struct {
	landqueue.Git
	fixture *landQueueFixture
}

func (g targetMovedBeforeApply) Apply(ctx context.Context, req wire.GitLandApplyRequest) (wire.GitLandApplyResponse, error) {
	f := g.fixture
	f.git(f.remote, "update-ref", landTargetRef, f.competing, req.ExpectedTargetOID)
	return g.Git.Apply(ctx, req)
}

type mismatchedTreeReadback struct {
	landqueue.Git
	tree string
}

func (g mismatchedTreeReadback) ReadTarget(ctx context.Context, req wire.GitLandReadTargetRequest) (wire.GitLandReadTargetResponse, error) {
	read, err := g.Git.ReadTarget(ctx, req)
	if err == nil && read.OperationReceipt != nil {
		// Keep the actual ref and write receipt and simulate a bad tree observation.
		read.TreeOID = g.tree
	}
	return read, err
}

func (f *landQueueFixture) run(outcome landqueue.Outcome, reason landqueue.Reason) landqueue.Report {
	f.t.Helper()
	dir, err := os.OpenRoot(f.t.TempDir())
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() {
		if err := dir.Close(); err != nil {
			f.t.Error(err)
		}
	}()
	id, err := landqueue.NewID()
	if err != nil {
		f.t.Fatal(err)
	}
	report := f.coordinator.Run(f.t.Context(), dir, landqueue.NewJournal(id, f.manifest))
	if report.Outcome != outcome || report.Reason != reason {
		for _, item := range report.Items {
			if item.Key == report.BlockingItem {
				f.t.Logf("item %s: failure=%+v cleanup=%+v", item.Key, item.Failure, item.Cleanup)
			}
		}
		f.t.Fatalf("want %s/%s, got %s/%s: failure=%+v items=%+v", outcome, reason, report.Outcome, report.Reason, report.Failure, report.Items)
	}
	return report
}

func (f *landQueueFixture) targetHead() string {
	f.t.Helper()
	return f.git(f.remote, "rev-parse", landTargetRef)
}

func (f *landQueueFixture) assertClean() {
	f.t.Helper()
	base := f.manifest.Items[0].Source.BaseOID
	entries := f.git(f.root, "worktree", "list", "--porcelain")
	if strings.Count(entries, "worktree ") != 1 || f.git(f.root, "for-each-ref", "refs/weft/land") != "" ||
		f.git(f.root, "status", "--porcelain") != "" || f.git(f.root, "rev-parse", "HEAD") != base {
		f.t.Fatalf("landing left changes or scratch worktrees: %s", entries)
	}
	for _, item := range f.manifest.Items {
		if got := f.git(f.root, "rev-parse", item.Source.Ref); got != item.Source.HeadOID {
			f.t.Fatalf("source %s moved: %s", item.Key, got)
		}
	}
}

func TestLandQueueThreeResultsInOrder(t *testing.T) {
	f := newLandQueueFixture(t, "")
	report := f.run(landqueue.AllLanded, "")
	if len(report.Items) != 3 {
		t.Fatalf("want three landed items: %+v", report.Items)
	}
	parent := f.initial
	for i, item := range report.Items {
		if item.Key != f.manifest.Items[i].Key || item.State != "landed" || item.AppliedCommit == "" {
			t.Fatalf("unexpected item %d: %+v", i, item)
		}
		if got := f.git(f.remote, "rev-parse", item.AppliedCommit+"^"); got != parent {
			t.Fatalf("parent of %s = %s, want %s", item.Key, got, parent)
		}
		tree := f.git(f.remote, "rev-parse", item.AppliedCommit+"^{tree}")
		if item.VerifiedTree != tree || item.ObservedTree != tree {
			t.Fatalf("wrong tree for %s: %+v, want %s", item.Key, item, tree)
		}
		if got := f.git(f.remote, "show", item.AppliedCommit+":"+item.Key); got != item.Key {
			t.Fatalf("missing result %s", item.Key)
		}
		parent = item.AppliedCommit
	}
	if f.targetHead() != parent {
		t.Fatal("target does not end at final applied commit")
	}
	f.assertClean()
}

func TestLandQueueTargetMovedAfterVerification(t *testing.T) {
	f := newLandQueueFixture(t, "move")
	report := f.run(landqueue.Refused, landqueue.Reason(wire.GitLandTargetMoved))
	if report.BlockingItem != "alpha" || report.Items[0].VerifiedTree == "" || report.Items[1].State != "unattempted" ||
		report.Items[2].State != "unattempted" || f.targetHead() != f.competing {
		t.Fatalf("target race did not stop after verification of the first item: %+v", report)
	}
	f.assertClean()
}

func TestLandQueueVerificationRedOnRebasedTree(t *testing.T) {
	f := newLandQueueFixture(t, "red")
	f.git(f.root, "checkout", "-q", "result-alpha")
	verify := exec.CommandContext(t.Context(), "/bin/sh", "./check.sh")
	verify.Dir = f.root
	if out, err := verify.CombinedOutput(); err != nil {
		t.Fatalf("original branch must pass: %v %s", err, out)
	}
	f.git(f.root, "checkout", "-q", "operator")
	report := f.run(landqueue.Refused, landqueue.VerificationRed)
	if report.BlockingItem != "alpha" || report.Items[0].Reason != landqueue.VerificationRed || f.targetHead() != f.initial {
		t.Fatalf("expected named refusal on rebased tree: %+v", report)
	}
	f.assertClean()
}

func TestLandQueueTreeMismatch(t *testing.T) {
	f := newLandQueueFixture(t, "mismatch")
	report := f.run(landqueue.Stopped, landqueue.TreeMismatch)
	item := report.Items[0]
	if item.AppliedCommit != f.targetHead() || f.targetHead() == f.initial || report.Items[1].State != "unattempted" ||
		item.ObservedTree == "" || item.ObservedTree == item.VerifiedTree {
		t.Fatalf("mismatch must retain the acknowledgment and stop: %+v", report)
	}
	f.assertClean()
}

func TestLandQueueConflictSecondOfThree(t *testing.T) {
	f := newLandQueueFixture(t, "conflict")
	report := f.run(landqueue.Refused, landqueue.Reason(wire.GitLandRebaseConflict))
	if report.Items[0].State != "landed" || report.Items[0].AppliedCommit != f.targetHead() ||
		report.BlockingItem != "beta" || report.Items[2].State != "unattempted" {
		t.Fatalf("conflict must preserve just the first landing: %+v", report)
	}
	f.assertClean()
}

func TestLandQueueVerificationEnvironment(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	setVersion := func(version string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "make"), []byte("#!/bin/sh\necho Fixture make "+version+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, version := range []string{"4.2", "4.3"} {
		f := newLandQueueFixture(t, "environment")
		setVersion("4.3")
		f.git(f.root, "checkout", "-q", "result-alpha")
		result, err := (&verification.BuildTestGate{}).Evaluate(t.Context(), verification.VerificationInput{Root: f.root})
		if err != nil || !result.CheckSucceeded {
			t.Fatalf("source did not pass: %+v %v", result, err)
		}
		f.git(f.root, "checkout", "-q", "operator")
		marker := f.marker
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		setVersion(version)
		if version == "4.2" {
			report := f.run(landqueue.Stopped, landqueue.VerificationUnavailable)
			if _, err := os.Stat(marker); !os.IsNotExist(err) || f.targetHead() != f.initial || report.BlockingItem != "alpha" || report.Failure == nil || !strings.Contains(report.Failure.Detail, "tool_version_mismatch") {
				t.Fatalf("unexpected verification or write: %+v %v", report.Failure, err)
			}
		} else {
			_ = f.run(landqueue.AllLanded, "")
			if data, err := os.ReadFile(marker); err != nil || strings.Count(string(data), "ran") != 3 {
				t.Fatalf("commands: %q %v", data, err)
			}
		}
	}
}

func TestPrefixQueueIsolation(t *testing.T) {
	// A host setting available at the source is absent from the prepared sandbox.
	t.Setenv("GOTMPDIR", t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	marker := filepath.Join(bin, "calls")
	body := "#!/bin/sh\necho \"$*\" >> '" + marker + "'\nif [ \"$1\" = version ]; then echo go version go1.2.3 system/arch; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	f := newLandQueueFixture(t, "prefix-isolated")
	f.git(f.root, "checkout", "-q", "result-alpha")
	ev, err := (&verification.BuildTestGate{}).Evaluate(t.Context(), verification.VerificationInput{Root: f.root})
	if err != nil || !ev.CheckSucceeded {
		t.Fatalf("source: %+v %v", ev, err)
	}
	f.git(f.root, "checkout", "-q", "operator")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	report := f.run(landqueue.Stopped, landqueue.VerificationUnavailable)
	if _, err := os.Stat(marker); !os.IsNotExist(err) || f.targetHead() != f.initial || report.Failure == nil || !strings.Contains(report.Failure.Detail, "missing_env: GOTMPDIR") {
		t.Fatalf("isolation: %+v %v", report.Failure, err)
	}
}

func TestPrefixQueueRecheck(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	for _, version := range []string{"go1.2.4", "go1.2.3"} {
		f := newLandQueueFixture(t, "prefix")
		marker := filepath.Join(t.TempDir(), "calls")
		body := "#!/bin/sh\nif [ \"$1\" = version ]; then echo go version " + version + " system/arch; else echo \"$*\" >> '" + marker + "'; fi\n"
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		if version == "go1.2.4" {
			report := f.run(landqueue.Stopped, landqueue.VerificationUnavailable)
			if _, err := os.Stat(marker); !os.IsNotExist(err) || f.targetHead() != f.initial || report.Failure == nil || !strings.Contains(report.Failure.Detail, "tool_version_mismatch") {
				t.Fatalf("drift verdict %+v %v", report.Failure, err)
			}
		} else {
			_ = f.run(landqueue.AllLanded, "")
			data, err := os.ReadFile(marker)
			if err != nil || strings.Count(string(data), "build ./...") != 3 || strings.Count(string(data), "test -timeout=4m30s -count=1 -v") != 3 {
				t.Fatalf("prepared calls %q %v", data, err)
			}
		}
	}
}
