//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/maintenance"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/landqueue/ingress"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

type ingressLifecycle struct{ clifixture.TaskLifecycle }

func (ingressLifecycle) ResolveWorkflowStartState(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return dispatch.WorkflowStartStateAnswer{StartState: "first", ProcessName: "cli-fixture", Source: "status"}, nil
}

type ingressEngine struct {
	cliFixtureEngine
	mode string
}

func (e *ingressEngine) Execute(ctx context.Context, l executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	output, err := e.cliFixtureEngine.Execute(execproc.WithProcessIdentityProbe(ctx, clifixture.DirtyResultProbe{}), l, ws)
	if err != nil {
		return output, err
	}
	switch e.mode {
	case "review", "dirty", "other-stop":
		return output, &executor.EscalationError{Question: "check delivery"}
	case "failed":
		return output, errors.New("fixture failure")
	}
	return output, nil
}

type ingressFixture struct {
	t                                               *testing.T
	root, id, landing, dir, key, path, branch, head string
	service                                         *dispatch.Service
}

func fixtureDigest(parts ...any) string {
	raw, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func newIngressFixture(t *testing.T, mode string) *ingressFixture {
	t.Helper()
	root, _, _, a, deps := cliWorkflowFixture(t)
	layout, err := a.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	f := &ingressFixture{t: t, root: root, id: "fixture-delivery", landing: layout.Landing()}
	common := filepath.Join(root, ".git")
	project := fixtureDigest(root, common)
	f.dir = filepath.Join(f.landing, "ingress", project)
	f.key = fixtureDigest(project, f.id, 1)
	f.path = filepath.Join(f.dir, "items", f.key+".json")
	// Seed the opt-in independently. The red test must reach a completed run.
	if err := os.MkdirAll(filepath.Dir(f.path), 0700); err != nil {
		t.Fatal(err)
	}
	if mode != "off" && mode != "duplicate" {
		raw, _ := json.Marshal(map[string]any{"version": 1, "project": root, "repository": common, "enabled": true})
		if err := os.WriteFile(filepath.Join(f.dir, "policy.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a.TaskOwner = "fixture"
	a.ReferenceBootstrap = func(ctx context.Context, s *adhoclease.Store) (wire.AdhocIssuerBootstrap, error) {
		return s.ReferenceBootstrap(ctx, "fixture")
	}
	scope := wire.AdhocAttachmentScope{
		Audience: "fixture", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: root,
	}
	a.TaskCall = adhocpolicy.New(scope, func(_ context.Context, p wire.AdhocEffectParams) (string, error) {
		switch p.Operation.Kind {
		case "reserve":
			if mode == "refused" {
				return "", errors.New("reservation refused")
			}
			return "reserved", nil
		case "complete", "fail", "escalate":
			return "closing", nil
		case "release":
			return "closed", nil
		}
		return "active", nil
	}).Call
	engine := &ingressEngine{mode: mode}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return engine, nil }
	a.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
			o, err := next(ctx, in)
			if mode == "dirty" || mode == "other-stop" {
				for _, receipt := range o.Events {
					if e := receipt.Event; e != nil && e.Kind == "terminal_outcome" {
						if mode == "dirty" {
							e.Payload = append([]byte(`{"result_dirty":true,`), e.Payload[1:]...)
						} else {
							e.Payload = bytes.ReplaceAll(e.Payload, []byte(executor.EscalationReasonHumanReviewRequest), []byte("BUDGET_EXHAUSTED"))
						}
					}
				}
			}
			if mode == "duplicate" || mode == "conflict" {
				for _, event := range o.Events {
					if event.Event != nil && event.Event.Kind == "terminal_outcome" {
						duplicate := *event.Event
						if mode == "conflict" {
							duplicate.Payload = append(bytes.Clone(duplicate.Payload), ' ')
						}
						event.Event = &duplicate
						o.Events = append(o.Events, event)
						break
					}
				}
			}
			if mode == "admission-refused" {
				f.branch = clifixture.Git(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease")
				f.head = clifixture.Git(t, root, "rev-parse", f.branch)
				clifixture.Git(t, root, "update-ref", f.branch, "HEAD", f.head)
			}
			return o, err
		}
	}
	policy := ingressLifecycle{}
	f.service = dispatch.NewService(dispatch.Deps{
		ProjectRoot: root, ProcessResolver: deps.ProcessResolver, Adhoc: a, MintRunID: func() string { return f.id },
		Hydration:                  &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()},
		WorkflowStartStateResolver: policy,
		PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
			return dispatch.PrerequisiteResult{MayBegin: true}, nil
		},
	})
	cli.BindDispatchForTest(testaccess.New(), t.Cleanup, &clifixture.ForegroundInvoker{Service: f.service})
	return f
}

func (f *ingressFixture) run(code int, outcome string) string {
	f.t.Helper()
	var buf bytes.Buffer
	tasksDispatchCmd.SetOut(&buf)
	tasksDispatchCmd.SetArgs([]string{"task", "--placement", "adhoc", "--executor", "fixture", "--root", f.root, "--workflow", "cli-fixture", "--admission-key", "delivery"})
	err := tasksDispatchCmd.Execute()
	got := 0
	if err != nil {
		got = cli.CommandExitCodeForTest(testaccess.New(), err)
	}
	i := strings.LastIndex(buf.String(), "outcome="+outcome+" exit_code=")
	if got != code || i < 0 {
		f.t.Fatalf("want %s/%d, got %d %v\n%s", outcome, code, got, err, buf.String())
	}
	return buf.String()[i:]
}

func (f *ingressFixture) land(code int, args ...string) string {
	f.t.Helper()
	exe := cliartifact.RequiredCLIExecutable(f.t)
	cmd := exec.CommandContext(f.t.Context(), exe,
		append([]string{"-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli", "land", "--root", f.root}, args...)...)
	cmd.Dir = f.root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
		f.t.Fatalf("land %v: want %d, got %v: %s %s", args, code, err, out, stderr.String())
	}
	return string(out)
}

func (f *ingressFixture) pending() []byte {
	f.t.Helper()
	raw, err := os.ReadFile(f.path)
	if err != nil {
		f.t.Fatalf("missing pending item: %v", err)
	}
	var m struct {
		State, Key string
		RunID      string `json:"run_id"`
		Task       string `json:"task_id"`
		Attempt    int
		Source     wire.GitLandSource
		EventID    string `json:"event_id"`
	}
	if err = json.Unmarshal(raw, &m); err != nil || m.State != "pending_review" || m.Key != f.key ||
		m.RunID != f.id || m.Attempt != 1 || m.Task != "task" || m.EventID == "" ||
		m.Source.Repository != filepath.Join(f.root, ".git") || m.Source.BaseOID != clifixture.Git(f.t, f.root, "rev-parse", "HEAD") ||
		m.Source.HeadOID != clifixture.Git(f.t, f.root, "rev-parse", m.Source.Ref) {
		f.t.Fatalf("invalid evidence %s: %v", raw, err)
	}
	return raw
}

func (f *ingressFixture) manual(code int) string {
	return f.land(code, "enqueue", "--run-id", f.id, "--attempt", "1")
}

func (f *ingressFixture) empty() {
	f.t.Helper()
	entries, err := filepath.Glob(filepath.Join(f.dir, "items", "*.json"))
	if err != nil || len(entries) > 0 {
		f.t.Fatalf("unexpected enqueue: %v %v", entries, err)
	}
}

func TestAdhocCompletionAutoEnqueuesTaskResult(t *testing.T) {
	f := newIngressFixture(t, "")
	line := f.run(0, "completed")
	raw := f.pending()
	if !bytes.Contains(raw, []byte("receipt_ref")) || !strings.Contains(line, "enqueue=pending_review enqueue_key="+f.key) {
		t.Fatalf("%s %s", line, raw)
	}
	clifixture.LaunchWait(t, cliartifact.RequiredCLIExecutable(t), f.root, f.id).Check(t, 0, line, "")
	if out := f.land(0, "inbox"); !strings.Contains(out, f.key) {
		t.Fatal(out)
	}
}

func TestFailedOrRefusedRunNeverEnqueues(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{{"failed", 5}, {"refused", 2}, {"other-stop", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIngressFixture(t, tc.name)
			outcome := tc.name
			if tc.name == "other-stop" {
				outcome = "escalated"
			}
			before := clifixture.Git(t, f.root, "rev-parse", "HEAD")
			if line := f.run(tc.code, outcome); strings.Contains(line, "enqueue=") {
				t.Fatal(line)
			}
			f.empty()
			if out := f.manual(3); !strings.Contains(out, "admission-refused") {
				t.Fatal(out)
			}
			f.empty()
			f.promote("--review-ref", "human-approval")
			if clifixture.Git(t, f.root, "rev-parse", "HEAD") != before {
				t.Fatal("ineligible terminal advanced target")
			}
		})
	}
}

func TestAutoEnqueueQueueBusy(t *testing.T) { checkEnqueueFailure(t, "queue-busy") }

func TestAutoEnqueueAdmissionRefused(t *testing.T) { checkEnqueueFailure(t, "admission-refused") }

func TestAutoEnqueueStoreError(t *testing.T) { checkEnqueueFailure(t, "store-error") }

func checkEnqueueFailure(t *testing.T, reason string) {
	f := newIngressFixture(t, reason)
	repair := func() { clifixture.Git(t, f.root, "update-ref", f.branch, f.head) }
	if reason == "queue-busy" {
		dir, err := os.OpenRoot(filepath.Dir(f.path))
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		unlock, err := maintenance.LockCoordinatorFile(t.Context(), dir, f.key+".lock")
		if err != nil {
			t.Fatal(err)
		}
		repair = unlock
	} else if reason == "store-error" {
		items := filepath.Dir(f.path)
		if err := os.Remove(items); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(items, nil, 0600); err != nil {
			t.Fatal(err)
		}
		repair = func() {
			if err := os.Remove(items); err != nil {
				t.Fatal(err)
			}
		}
	}
	line := f.run(9, "completed")
	if !strings.Contains(line, "exit_code=9 ") || !strings.Contains(line, "provider_terminal=confirmed") ||
		!strings.Contains(line, "run_exit_code=0 enqueue=failed enqueue_reason="+reason) {
		t.Fatal(line)
	}
	repair()
	clifixture.LaunchWait(t, cliartifact.RequiredCLIExecutable(t), f.root, f.id).Check(t, 9, line, "")
	f.run(2, "refused")
	f.empty()
	f.manual(0)
	before := f.pending()
	f.manual(0)
	if !bytes.Equal(before, f.pending()) {
		t.Fatal("manual retry replaced item")
	}
	clifixture.LaunchWait(t, cliartifact.RequiredCLIExecutable(t), f.root, f.id).Check(t, 9, line, "")
}

func (f *ingressFixture) promote(extra ...string) string {
	return f.land(3, append([]string{"--from-ingress", f.key, "--repository", filepath.Join(f.root, ".git"), "--target-ref", "refs/heads/main",
		"--git-provider", "weft-local", "--verification-provider", "weft-local"}, extra...)...)
}

func TestPendingReviewCanNeverLand(t *testing.T) {
	f := newIngressFixture(t, "")
	before := clifixture.Git(t, f.root, "rev-parse", "HEAD")
	f.run(0, "completed")
	f.pending()
	if out := f.land(3, "--queue", f.path); !strings.Contains(out, "invalid-queue") {
		t.Fatal(out)
	}
	if out := f.promote(); !strings.Contains(out, "missing-review-verdict") {
		t.Fatal(out)
	}
	if out := f.promote("--review-ref", "fabricated"); !strings.Contains(out, "missing-review-verdict") || !strings.Contains(out, "different policy provider store") {
		t.Fatal(out)
	}
	if clifixture.Git(t, f.root, "rev-parse", "HEAD") != before {
		t.Fatal("unreviewed result landed")
	}
}

func TestEscalatedIngressRequiresHumanAcceptance(t *testing.T) {
	f := newIngressFixture(t, "review")
	line := f.run(3, "escalated")
	f.pending()
	if out := f.land(0, "inbox"); !strings.Contains(out, "requires_human_acceptance") {
		t.Fatal(out)
	}
	f.manual(0)
	if !strings.Contains(line, "enqueue=pending_review") {
		t.Fatal(line)
	}
	if out := f.promote("--review-ref", "approved"); !strings.Contains(out, "missing-review-verdict") {
		t.Fatal(out)
	}
}

func TestAutoEnqueuePolicyAndRedelivery(t *testing.T) {
	f := newIngressFixture(t, "duplicate")
	policy := func(action string, want bool) {
		t.Helper()
		if out := f.land(0, "auto-enqueue", action); strings.TrimSpace(out) != fmt.Sprintf(`{"enabled":%t}`, want) {
			t.Fatal(out)
		}
	}
	policy("status", false)
	policy("on", true)
	policy("status", true)
	line := f.run(0, "completed")
	before := f.pending()
	policy("off", false)
	policy("status", false)
	f.run(2, "refused")
	f.manual(0)
	if !bytes.Equal(before, f.pending()) {
		t.Fatal("duplicate delivery changed evidence")
	}
	clifixture.LaunchWait(t, cliartifact.RequiredCLIExecutable(t), f.root, f.id).Check(t, 0, line, "")
}

func TestAutoEnqueueConflictingTerminalReports(t *testing.T) {
	f := newIngressFixture(t, "conflict")
	if line := f.run(9, "completed"); !strings.Contains(line, "enqueue_reason=admission-refused") {
		t.Fatal(line)
	}
	f.empty()
	f.manual(3)
	f.empty()
}

func TestAutoEnqueueDefaultOffAllowsOnlyExactManualAttempt(t *testing.T) {
	f := newIngressFixture(t, "off")
	line := f.run(0, "completed")
	if strings.Contains(line, "enqueue=") {
		t.Fatal(line)
	}
	f.empty()
	f.land(3, "enqueue", "--run-id", f.id, "--attempt", "2")
	f.empty()
	f.manual(0)
	before := f.pending()
	altered := bytes.Replace(before, []byte(`"event_id":"`), []byte(`"event_id":"other-`), 1)
	if err := os.WriteFile(f.path, altered, 0600); err != nil {
		t.Fatal(err)
	}
	f.manual(3)
	if raw, err := os.ReadFile(f.path); err != nil || !bytes.Equal(raw, altered) {
		t.Fatal("conflicting item replaced", err)
	}
	if out := f.promote("--review-ref", "fabricated"); !strings.Contains(out, "admission-refused") {
		t.Fatal(out)
	}
	clifixture.LaunchWait(t, cliartifact.RequiredCLIExecutable(t), f.root, f.id).Check(t, 0, line, "")
}

func TestAutoEnqueueTasklessJSON(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprintf("broken-policy-%t", broken), func(t *testing.T) {
			f := newIngressFixture(t, "")
			if broken {
				if err := os.WriteFile(filepath.Join(f.dir, "policy.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var buf bytes.Buffer
			tasksDispatchCmd.SetOut(&buf)
			tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--root", f.root, "--output-format", "json"})
			err := tasksDispatchCmd.Execute()
			var out dispatch.RunTerminal
			if json.Unmarshal(buf.Bytes(), &out) != nil || out.Outcome != "completed" {
				t.Fatalf("%v %s", err, buf.String())
			}
			if broken {
				if err == nil || cli.CommandExitCodeForTest(testaccess.New(), err) != 9 || out.Code != 9 || out.RunExitCode == nil ||
					*out.RunExitCode != 0 || out.Enqueue != "failed" || out.EnqueueReason != "store-error" {
					t.Fatalf("%v %s", err, buf.String())
				}
				f.empty()
				f.manual(0)
			} else if err != nil || out.EnqueueKey != f.key || out.Enqueue != "pending_review" {
				t.Fatalf("%v %s", err, buf.String())
			}
			raw, err := os.ReadFile(f.path)
			if err != nil || bytes.Contains(raw, []byte("task_id")) || bytes.Contains(raw, []byte("lease_token")) || bytes.Contains(raw, []byte("fixture work")) {
				t.Fatalf("taskless item: %v %s", err, raw)
			}
		})
	}
}

func TestAutoEnqueueOnlyCleanHumanReview(t *testing.T) {
	for _, mode := range []string{"other-stop", "dirty"} {
		t.Run(mode, func(t *testing.T) {
			f := newIngressFixture(t, mode)
			if mode == "dirty" {
				if line := f.run(9, "escalated"); !strings.Contains(line, "run_exit_code=3 enqueue=failed enqueue_reason=admission-refused") {
					t.Fatal(line)
				}
			} else if line := f.run(3, "escalated"); strings.Contains(line, "enqueue=") {
				t.Fatal(line)
			}
			f.empty()
			f.manual(3)
			f.empty()
		})
	}
}

// Model a previous import without granting any admission in the fixture.
// Neither repeat nor conflicting imports may run or replace that journal.
func TestLandIngressJournalOwnsRepeatImport(t *testing.T) {
	f := newIngressFixture(t, "")
	f.run(0, "completed")
	var item ingress.Item
	if err := json.Unmarshal(f.pending(), &item); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(f.root, ".git")
	store := ingress.Store{Project: f.root, Repository: repo}
	id := store.JournalID(f.key)
	// The importer pins a task-bearing item's review as owner input, so a
	// previous import of the same result carries the same pin.
	ownerInput, err := json.Marshal(map[string]string{"task_id": item.TaskID, "review_ref": "original"})
	if err != nil {
		t.Fatal(err)
	}
	manifest := landqueue.Manifest{Version: 1, Scope: wire.GitLandScope{Project: f.root, Repository: repo, TargetRef: "refs/heads/main"},
		GitProvider: "weft-local", VerificationProvider: "weft-local",
		Items: []landqueue.Item{{Key: f.key, Source: item.Source, Run: &landqueue.RunReference{ID: f.id, Attempt: 1}, ReviewRef: "original", OwnerInput: ownerInput}}}
	journal := landqueue.NewJournal(id, manifest)
	path := filepath.Join(f.landing, id+".json")
	before, err := json.Marshal(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	if out := f.promote("--review-ref", "original"); !strings.Contains(out, "land resume --queue-id "+id) {
		t.Fatal(out)
	}
	if out := f.promote("--review-ref", "other"); !strings.Contains(out, "conflicting import") {
		t.Fatal(out)
	}
	if out := f.land(0, "inbox"); !strings.Contains(out, id) || !strings.Contains(out, "imported") {
		t.Fatal(out)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("journal changed", err)
	}
}
