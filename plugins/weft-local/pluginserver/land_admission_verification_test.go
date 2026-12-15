package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/verification"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

func TestLandAdmissionSettledVerification(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
	}{
		{name: "passing"},
		{name: "missing-command", detail: "./check second"},
		{name: "result-deletes-policy", detail: "./check first"},
		{name: "result-shadows-policy", detail: "./check first"},
		{name: "result-shadows-with-receipt", detail: "required standalone policy"},
		{name: "result-adds-command"},
		{name: "result-removes-command", detail: "./check second"},
		{name: "target-strengthens", detail: "./check extra"},
		{name: "out-of-order", detail: "./check first"},
		{name: "other-head", detail: "./check first"},
		{name: "other-ref", detail: "./check first"},
		{name: "failed-command", detail: `"./check second" failed with exit 17`},
		{name: "no-receipt", detail: "./check first"},
		{name: "invalid-policy", detail: "verification_policy_binding: .weft/verification.yaml"},
		{name: "no-declaration"},
		{name: "legacy-workflow"},
		{name: "environment"},
		{name: "prefix"},
		{name: "prefix-selected"},
		{name: "prefix-stripped", detail: "environment"},
		{name: "prefix-mismatch", detail: "prefix"},
		{name: "prefix-timeout", detail: "timeout"},
		{name: "environment-workflow"},
		{name: "environment-result-only"},
		{name: "environment-stripped", detail: "environment"},
		{name: "environment-workflow-stripped", detail: "environment"},
		{name: "environment-result-only-stripped", detail: "environment"},
		{name: "environment-downgraded", detail: "environment"},
		{name: "environment-weakened", detail: "environment"},
		{name: "environment-shadowed", detail: "environment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCoordFixture(t)
			ref, targetHead, receipt := verificationDelivery(t, f, tc.name)
			f.settleVerificationDelivery(t, ref, receipt, tc.name != "failed-command")
			task, err := f.store.GetTask(t.Context(), f.task)
			if err != nil {
				t.Fatal(err)
			}
			e, _, err := releasecode.BuildTaskEvidence(t.Context(), f.root, ref.BaseCommit, ref.HeadCommit, task.ProjectID, "fixture-review")
			if err != nil {
				t.Fatal(err)
			}
			e.Provider = releasecode.Provider{ID: "fixture", Source: "installed", Evaluator: "independent", EvaluatorVersion: "1", PolicyVersion: "1"}
			e.Actor, e.Complete, e.Reason = "reviewer", true, "reviewed the whole fixture delivery"
			for i := range e.Files {
				e.Files[i].ApplicableChecks, e.Files[i].CompletedChecks = 1, 1
			}
			body, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			review, err := f.store.CreateReviewResult(t.Context(), model.CreateReviewResult{
				TaskID: task.ID, ReviewType: model.ReviewTypeCode, Verdict: model.ReviewVerdictApproved,
				FindingsJSON: "[]", EvidenceJSON: string(body),
			})
			if err != nil {
				t.Fatal(err)
			}
			scope := wire.GitLandScope{Project: f.root, Repository: "target", TargetRef: "refs/heads/main"}
			router := verificationAdmissionRouter(t, f.plugin)
			policy := app.NewLandAdmissionPolicy(landqueue.AdmissionClient{Router: router, Scope: scope})
			dir, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dir.Close() })
			holds := landqueue.NewHoldStore(dir)
			if _, err := holds.Set(t.Context(), scope, "stop after admission", "operator"); err != nil {
				t.Fatal(err)
			}
			run := &landqueue.RunReference{ID: f.adapter.Grant.Run.RunID, Attempt: 1}
			j := landqueue.NewJournal("verification-admission", landqueue.Manifest{
				Version: 1, Scope: scope, Items: []landqueue.Item{{Key: "delivery", Run: run, ReviewRef: review.ID}},
			})
			// A real hold stops the queue after admission and before verification of the rebased tree.
			c := landqueue.Coordinator{Git: landqueue.GitClient{Router: router, CleanupRouter: router}, Ports: landqueue.Ports{
				Admit: policy.Admit, AdmitAtTarget: policy.AdmitAtTarget, CheckHold: holds.Check,
			}}
			if tc.name == "target-strengthens" {
				target := filepath.Join(f.inputs.TempDir, "target")
				newHead := strings.TrimSpace(pruneGit(t, target, "rev-parse", "refs/heads/strengthened"))
				// Advance the target after initial admission, before Git reads the preparation base.
				c.Ports.CheckHold = func(context.Context, wire.GitLandScope) *landqueue.Failure {
					pruneGit(t, target, "update-ref", scope.TargetRef, newHead, targetHead)
					targetHead = newHead
					return nil
				}
			}
			report := c.Run(t.Context(), dir, j)
			if tc.detail == "" {
				if report.Reason != landqueue.Held || j.Items[0].Admission.ReviewReference != review.ID || j.Items[0].Admission.VerificationTargetOID != targetHead {
					t.Fatalf("result was not admitted before the hold: %+v", report.Failure)
				}
			} else if report.Reason != landqueue.MissingEngineEvidence || report.BlockingItem != "delivery" ||
				report.Failure == nil || !strings.Contains(report.Failure.Detail, tc.detail) || report.Failure.NextStep == "" || !strings.Contains(report.Failure.Detail, targetHead) ||
				j.Items[0].Prepare != nil || (tc.name != "target-strengthens" && j.Items[0].Admission.Reference != "") {
				t.Fatalf("want verification refusal naming %q, got %+v", tc.detail, report.Failure)
			}
		})
	}
}

func verificationDelivery(t *testing.T, f *coordFixture, scenario string) (executor.WorkspaceResultRef, string, json.RawMessage) {
	t.Helper()
	git := func(args ...string) string {
		return strings.TrimSpace(pruneGit(t, f.root, args...))
	}
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.root, path), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "operator")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	git("config", "commit.gpgSign", "false")
	write(".gitignore", "/.weft/*.db*\n/.weft/project-store.lock\n", 0o600)
	const policyPath = ".weft/verification.yaml"
	targetPolicy := "verification: {commands: [[./check, first], [./check, second]]}\n"
	qualified := strings.Replace(targetPolicy, "]]}", "]], environment: {required: [PATH], image: build:stable}}", 1)
	if strings.HasPrefix(scenario, "environment") && !strings.HasPrefix(scenario, "environment-result-only") {
		targetPolicy = qualified
	}
	write("check", "#!/bin/sh\nexit 0\n", 0o700)
	const prefix = "verification: {go_test: [go, test], test_timeout: 5s, environment: {required: [HOME]}}\n"
	switch scenario {
	case "prefix", "prefix-selected", "prefix-stripped", "prefix-mismatch", "prefix-timeout":
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
		write("go.mod", "module fixture\n", 0600)
		write(".weft/process.yaml", coordinationFixtureProcess+prefix, 0600)
	case "environment-workflow", "environment-workflow-stripped":
		write(".weft/process.yaml", coordinationFixtureProcess+qualified, 0600)
	case "no-declaration", "environment-result-only", "environment-result-only-stripped":
	case "invalid-policy":
		write(policyPath, "verification: {commands: []}\n", 0o600)
	default:
		write(policyPath, targetPolicy, 0o600)
	}
	if scenario == "legacy-workflow" {
		write(".weft/process.yaml", coordinationFixtureProcess+"verification: {commands: [[./check, legacy]]}\n", 0o600)
	}
	git("add", "-A")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	target := filepath.Join(f.inputs.TempDir, "target")
	git("init", "-q", "--bare", target)
	git("remote", "add", "target", target)
	git("checkout", "-qb", "target-tip")
	write("target-change", "target only\n", 0o600)
	git("add", "--", "target-change")
	git("commit", "-qm", "target tip")
	targetHead := git("rev-parse", "HEAD")
	git("push", "-q", "target", "HEAD:refs/heads/main")
	if scenario == "target-strengthens" {
		write(policyPath, "verification: {commands: [[./check, first], [./check, second], [./check, extra]]}\n", 0o600)
		git("add", "--", policyPath)
		git("commit", "-qm", "strengthen target policy")
		git("push", "-q", "target", "HEAD:refs/heads/strengthened")
	}
	git("checkout", "-qb", "weft/lease/fixture-delivery", base)
	write("delivery", "delivery\n", 0o600)
	switch scenario {
	case "environment-result-only", "environment-result-only-stripped":
		write(policyPath, qualified, 0600)
	case "prefix-selected":
		write("changed.go", "package fixture\n", 0600)
	case "prefix-mismatch":
		write(".weft/process.yaml", coordinationFixtureProcess+strings.Replace(prefix, "go, test", "go, other", 1), 0600)
	case "prefix-timeout":
		write(".weft/process.yaml", coordinationFixtureProcess+strings.Replace(prefix, "5s", "7s", 1), 0600)
	case "environment-weakened":
		write(policyPath, strings.Replace(qualified, "required: [PATH], ", "", 1), 0600)
	case "environment-shadowed":
		write(".weft/process.yaml", coordinationFixtureProcess+qualified, 0600)
	case "result-deletes-policy":
		git("rm", "--", policyPath)
	case "result-shadows-policy":
		write(".weft/process.yaml", coordinationFixtureProcess+"verification: {commands: [[./check, legacy]]}\n", 0o600)
	case "result-shadows-with-receipt":
		write(".weft/process.yaml", coordinationFixtureProcess+targetPolicy, 0o600)
	case "result-adds-command":
		write(policyPath, "verification: {commands: [[./check, first], [./check, extra], [./check, second]]}\n", 0o600)
	case "result-removes-command":
		write(policyPath, "verification: {commands: [[./check, first]]}\n", 0o600)
	case "no-declaration":
		write(policyPath, targetPolicy, 0o600)
	}
	git("add", "-A")
	git("commit", "-qm", "result")
	ref := executor.WorkspaceResultRef{
		RepositoryCommonDir: filepath.Join(f.root, ".git"), Branch: git("symbolic-ref", "HEAD"),
		BaseCommit: base, HeadCommit: git("rev-parse", "HEAD"),
	}
	var raw json.RawMessage
	switch scenario {
	case "no-declaration", "legacy-workflow", "no-receipt", "invalid-policy", "result-deletes-policy", "result-shadows-policy":
	default:
		evaluation, err := (&verification.BuildTestGate{}).Evaluate(t.Context(), verification.VerificationInput{Root: f.root, BaseCommit: ref.BaseCommit, ResultRef: &ref})
		if err != nil || !evaluation.CheckSucceeded {
			t.Fatalf("real verification gate did not pass: %+v, %v", evaluation, err)
		}
		receipt, err := verification.DecodeReceipt(evaluation.Evidence)
		if err != nil {
			t.Fatal(err)
		}
		switch scenario {
		case "other-head":
			git("commit", "--allow-empty", "-qm", "new head with identical content")
			ref.HeadCommit = git("rev-parse", "HEAD")
		case "other-ref":
			receipt.ResultRef.Branch = "refs/heads/weft/lease/other"
		case "missing-command":
			receipt.Commands = receipt.Commands[:1]
		case "out-of-order":
			receipt.Commands[0], receipt.Commands[1] = receipt.Commands[1], receipt.Commands[0]
		case "failed-command":
			exit := 17
			receipt.Commands[1].RC = &exit
		}
		raw, err = json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(scenario, "prefix") {
			want := "no_packages"
			if scenario == "prefix-selected" {
				want = "tested"
			}
			if receipt.Version != 2 || receipt.Build == nil || receipt.Build.Selection != want {
				t.Fatalf("missing %s receipt: %s", want, raw)
			}
		}
		if strings.HasPrefix(scenario, "environment") && receipt.Version != 2 {
			t.Fatal("gate did not produce v2")
		}
		if strings.HasSuffix(scenario, "-stripped") || scenario == "environment-downgraded" {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			delete(fields, "environment")
			if scenario == "environment-downgraded" {
				fields["version"] = json.RawMessage("1")
			}
			raw, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	git("checkout", "-q", "operator")
	// The operator checkout must not supply policy for the delivered commit.
	write(".weft/verification.yaml", "verification: {commands: [[./operator-only]]}\n", 0o600)
	return ref, targetHead, raw
}

func (f *coordFixture) settleVerificationDelivery(t *testing.T, ref executor.WorkspaceResultRef, receipt json.RawMessage, passed bool) {
	t.Helper()
	f.reserve(t)
	grant := f.adapter.Grant
	ctx := executor.WithLeaseBinding(t.Context(), grant.Binding())
	if err := f.adapter.Activate(ctx); err != nil {
		t.Fatal(err)
	}
	observer := f.host.NewProcessObserver(grant)
	if err := observer.BeforeStart(ctx, "fixture-launch"); err != nil {
		t.Fatal(err)
	}
	if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: "fixture-launch", Joined: true, DrainKnown: true}); err != nil {
		t.Fatal(err)
	}
	result := &executor.RunResult{Success: true, WorkspaceResultRef: &ref}
	if len(receipt) != 0 {
		result.GateResults = []gate.GateResult{{GateName: gatecatalog.Verification, Provider: "weft-local", Passed: passed, Evidence: receipt}}
	}
	complete, err := f.adapter.Request("complete", wire.TaskAdhocCommand{Result: result})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := f.adapter.Execute(ctx, complete); err != nil || r.Phase != "closing" {
		t.Fatalf("complete = %+v, %v", r, err)
	}
	if err := f.host.Fence(ctx, grant); err != nil {
		t.Fatal(err)
	}
	if r, err := f.adapter.Execute(ctx, f.request(t, "release")); err != nil || r.Phase != "closed" {
		t.Fatalf("release = %+v, %v", r, err)
	}
}

type verificationAdmissionTransport struct{ registry *Registry }

func (tr verificationAdmissionTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	raw, err := tr.registry.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)
	if err != nil {
		reply := requestErrorResponse(req.RequestID, err)
		return &reply, nil
	}
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, nil
}

func (verificationAdmissionTransport) Listen(context.Context) <-chan plugin.Message { return nil }
func (verificationAdmissionTransport) Close() error                                 { return nil }

func verificationAdmissionRouter(t *testing.T, provider *weftlocal.Plugin) *plugin.ComponentRouter {
	t.Helper()
	registry := NewRegistry()
	if _, err := RegisterStorageHandlers(registry, provider); err != nil {
		t.Fatal(err)
	}
	RegisterGateHandlers(registry, provider)
	registerGitLand(registry, provider)
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	pm.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceBundled, Manifest: &plugin.Manifest{
			Name: "weft-local", Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"storage": {Enabled: true}, "gates": {Enabled: true}, wire.ComponentGitHost: {Enabled: true},
			}),
		}},
		Transport: verificationAdmissionTransport{registry}, State: plugin.StateActive,
		ActiveComps: map[string]bool{"storage": true, "gates": true, wire.ComponentGitHost: true},
	})
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	return plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), pm.ComponentBindings("storage", "gates", wire.ComponentGitHost), func(string) error { return nil })
}
