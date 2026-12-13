package reviewchain

import (
	"context"
	"testing"

	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

type fakePort struct {
	calls int
	fn    func(spec ReviewerSpec) reviewer.Outcome
}

func (p *fakePort) Review(_ context.Context, spec ReviewerSpec, _ reviewer.Request, _ []codegate.CodeFile) reviewer.Outcome {
	p.calls++
	return p.fn(spec)
}

func testBinder(spec ReviewerSpec) (reviewer.Reviewer, error) {
	identity := testIdentity(spec.ID)
	switch spec.Kind {
	case KindStatic:
		identity.TrustKind = "deterministic"
		identity.Model = ""
	case KindCommand:
		identity.TrustKind = "external"
		identity.Model = spec.Model
		identity.Provider = reviewer.Provider{PluginID: spec.Provider.PluginID, DiscoverySource: spec.Provider.DiscoverySource, Component: spec.Provider.Component}
	case KindAttest:
		identity.TrustKind = "human"
		identity.Model = ""
	}
	return identity, nil
}

func commandSpec(id string) ReviewerSpec {
	return ReviewerSpec{
		ID: id, Kind: KindCommand,
		Provider:   Provider{PluginID: "command-reviewer", DiscoverySource: "user", Component: "command_review"},
		ScriptPath: "codex-review", Args: []string{},
		ReviewerID: id + "-reviewer", Model: "review-model",
	}
}

func chainPolicy(kinds ...ReviewerSpec) Policy {
	return Policy{Version: 1, Reviewers: kinds, Required: []string{"static"}}
}

func cleanFiles() []codegate.CodeFile {
	return []codegate.CodeFile{
		{Path: "a.go", Content: "package a\n\nfunc A() int { return 1 }\n"},
		{Path: "a_test.go", Content: "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n"},
	}
}

func cleanRoster() []reviewer.File {
	return []reviewer.File{
		{Path: "a.go", Status: "M", Bytes: 1, SHA256: repeat("a", 64)},
		{Path: "a_test.go", Status: "C", Bytes: 1, SHA256: repeat("b", 64)},
	}
}

func TestRunnerStopsAtStaticFailureWithoutInvokingJudge(t *testing.T) {
	policy := chainPolicy(
		ReviewerSpec{ID: "static", Kind: KindStatic},
		commandSpec("codex"),
	)
	judge := &fakePort{fn: func(ReviewerSpec) reviewer.Outcome { return reviewer.Outcome{Reason: "should not run"} }}
	runner := &Runner{Bind: testBinder, Ports: map[string]Port{KindStatic: StaticAdapter{}, KindCommand: judge}}
	scope := testScope(t)
	scope.Files = []reviewer.File{{Path: "a.go", Status: "M", Bytes: 1, SHA256: repeat("a", 64)}}
	files := []codegate.CodeFile{{Path: "a.go", Content: "package a\n\nvar key = \"AKIAIOSFODNN7EXAMPLE\"\n"}}
	got, err := runner.Run(context.Background(), policy, scope, files)
	if err != nil {
		t.Fatal(err)
	}
	if got.Stop != StopVeto {
		t.Fatalf("stop = %q, want veto (%+v)", got.Stop, got.Steps)
	}
	if len(got.Steps) != 1 || got.Steps[0].ReviewerID != "static" {
		t.Fatalf("steps = %+v, want only static", got.Steps)
	}
	if judge.calls != 0 {
		t.Fatalf("judge invoked %d times after static failure", judge.calls)
	}
}

func TestRunnerStopsOnHighFromAnyReviewer(t *testing.T) {
	policy := chainPolicy(ReviewerSpec{ID: "static", Kind: KindStatic}, commandSpec("codex"))
	judge := &fakePort{fn: func(ReviewerSpec) reviewer.Outcome {
		return reviewer.Outcome{Verdict: &reviewer.Response{Disposition: reviewer.Approved, Findings: []reviewer.Finding{{Severity: "HIGH", File: "a.go", Message: "bounds"}}}}
	}}
	runner := &Runner{Bind: testBinder, Ports: map[string]Port{KindStatic: StaticAdapter{}, KindCommand: judge}}
	scope := testScope(t)
	scope.Files = cleanRoster()
	got, err := runner.Run(context.Background(), policy, scope, cleanFiles())
	if err != nil {
		t.Fatal(err)
	}
	if got.Stop != StopVeto {
		t.Fatalf("stop = %q, want veto (%+v)", got.Stop, got.Steps)
	}
	if judge.calls != 1 || len(got.Steps) != 2 {
		t.Fatalf("steps = %+v calls = %d", got.Steps, judge.calls)
	}
}

func TestRunnerStopsOnInability(t *testing.T) {
	policy := chainPolicy(ReviewerSpec{ID: "static", Kind: KindStatic}, commandSpec("codex"))
	judge := &fakePort{fn: func(ReviewerSpec) reviewer.Outcome { return reviewer.Outcome{Reason: "timeout"} }}
	runner := &Runner{Bind: testBinder, Ports: map[string]Port{KindStatic: StaticAdapter{}, KindCommand: judge}}
	scope := testScope(t)
	scope.Files = cleanRoster()
	got, err := runner.Run(context.Background(), policy, scope, cleanFiles())
	if err != nil {
		t.Fatal(err)
	}
	if got.Stop != StopInability {
		t.Fatalf("stop = %q, want inability (%+v)", got.Stop, got.Steps)
	}
	last := got.Steps[len(got.Steps)-1]
	if last.Outcome.Verdict != nil || !last.Outcome.Retryable() {
		t.Fatalf("last outcome = %+v, want retryable no-verdict", last.Outcome)
	}
}

func TestRunnerStopsOnRefusal(t *testing.T) {
	policy := chainPolicy(ReviewerSpec{ID: "static", Kind: KindStatic}, commandSpec("codex"))
	judge := &fakePort{fn: func(ReviewerSpec) reviewer.Outcome {
		return reviewer.Outcome{Verdict: &reviewer.Response{Disposition: reviewer.Rejected, Findings: []reviewer.Finding{}, Summary: "no"}}
	}}
	runner := &Runner{Bind: testBinder, Ports: map[string]Port{KindStatic: StaticAdapter{}, KindCommand: judge}}
	scope := testScope(t)
	scope.Files = cleanRoster()
	got, err := runner.Run(context.Background(), policy, scope, cleanFiles())
	if err != nil {
		t.Fatal(err)
	}
	if got.Stop != StopRefused {
		t.Fatalf("stop = %q, want refused (%+v)", got.Stop, got.Steps)
	}
}

func TestRunnerKeepsOrderAndStopsAtPendingAttestation(t *testing.T) {
	policy := chainPolicy(
		ReviewerSpec{ID: "static", Kind: KindStatic},
		commandSpec("codex"),
		ReviewerSpec{ID: "attest", Kind: KindAttest},
	)
	judge := &fakePort{fn: func(ReviewerSpec) reviewer.Outcome {
		return reviewer.Outcome{Verdict: &reviewer.Response{Disposition: reviewer.Approved, Findings: []reviewer.Finding{}}}
	}}
	runner := &Runner{Bind: testBinder, Ports: map[string]Port{KindStatic: StaticAdapter{}, KindCommand: judge}}
	scope := testScope(t)
	scope.Files = cleanRoster()
	got, err := runner.Run(context.Background(), policy, scope, cleanFiles())
	if err != nil {
		t.Fatal(err)
	}
	if got.Stop != StopPendingAttestation {
		t.Fatalf("stop = %q, want pending attestation", got.Stop)
	}
	if len(got.Steps) != 3 || got.Steps[0].ReviewerID != "static" || got.Steps[1].ReviewerID != "codex" || got.Steps[2].ReviewerID != "attest" {
		t.Fatalf("steps out of order: %+v", got.Steps)
	}
	if judge.calls != 1 {
		t.Fatalf("judge calls = %d", judge.calls)
	}
}

type fakeReplay struct {
	out reviewer.Outcome
	hit bool
}

func (f *fakeReplay) Lookup(reviewer.Request) (reviewer.Outcome, bool, error) {
	return f.out, f.hit, nil
}

func TestRunnerReplaySeamSkipsPort(t *testing.T) {
	policy := chainPolicy(ReviewerSpec{ID: "static", Kind: KindStatic})
	static := &fakePort{fn: func(ReviewerSpec) reviewer.Outcome { return reviewer.Outcome{Reason: "should not run"} }}
	runner := &Runner{
		Bind:   testBinder,
		Ports:  map[string]Port{KindStatic: static},
		Replay: &fakeReplay{out: reviewer.Outcome{Verdict: &reviewer.Response{Disposition: reviewer.StructuralPassed}}, hit: true},
	}
	scope := testScope(t)
	scope.Files = cleanRoster()
	got, err := runner.Run(context.Background(), policy, scope, cleanFiles())
	if err != nil {
		t.Fatal(err)
	}
	if static.calls != 0 {
		t.Fatalf("port invoked despite stored verdict: %d", static.calls)
	}
	if got.Stop != StopCompleted || len(got.Steps) != 1 || got.Steps[0].Outcome.Verdict == nil {
		t.Fatalf("result = %+v", got)
	}
}
