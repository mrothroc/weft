//go:build darwin || linux

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/testutil/nativecapture"
)

type fixEngine struct {
	engine executor.RuntimeEngine
	visit  func(string)
}

func (e fixEngine) Execute(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
	e.visit(w.RootDir)
	return e.engine.Execute(ctx, l, w)
}

type fixFixture struct {
	dispatch.Deps
	in     dispatch.DispatchInput
	prior  dispatch.DispatchOutcome
	engine *adhoctest.Engine
	policy *adhoctest.RangeTaskPolicy
	ctx    context.Context
}

func newFixFixture(t *testing.T, native bool) *fixFixture {
	t.Helper()
	body := adhoctest.BaselineWorkflow
	if native {
		body = strings.Replace(body, "name: beta,", "name: beta, execution: {session_affinity: beta},", 1)
	}
	deps, engine, p := adhoctest.Ranged(t, body, &adhoctest.BaselineGates{})
	in := adhoctest.Input()
	in.Prompt = ""
	in.TaskID = "item"
	in.Workflow = "opaque-baseline"
	deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture", Model: "local"}}
	deps.Adhoc.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	ctx := execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{})
	f := &fixFixture{Deps: deps, in: in, engine: engine, policy: p, ctx: ctx}
	return f
}

func (f *fixFixture) complete(t *testing.T) {
	t.Helper()
	a, e := dispatch.NewService(f.Deps).Dispatch(f.ctx, f.in)
	if e != nil {
		t.Fatal(e)
	}
	f.prior = a
	f.in.AdmissionKey = "second"
	f.in.FixBase = a.Result.RefName
	f.in.FixFeedback = "review text"
	f.Adhoc.FixRounds = true
	f.Adhoc.ClaimReporting = true
	call := f.Adhoc.TaskCall
	f.Adhoc.TaskCall = func(ctx context.Context, m string, b json.RawMessage) (json.RawMessage, error) {
		if m != daemonproto.MethodTaskAdhocFixPosition {
			return call(ctx, m, b)
		}
		q, e := daemonproto.DecodeFixQuery(b)
		if e != nil {
			return nil, e
		}
		return json.Marshal(daemonproto.FixPosition{Query: q, Scope: q.Attachment.Task(q.Task, "lifetime", "1"), Updated: time.Now().UTC(), Completion: "audit", RunID: a.RunID, Base: a.Result.BaseCommit, Head: a.Result.HeadCommit, Entry: "alpha", Stage: "alpha", Action: "transform"})
	}
}

func (f *fixFixture) observe(fn func(string)) {
	f.Adhoc.EngineFactory = func(string) (executor.RuntimeEngine, error) { return fixEngine{f.engine, fn}, nil }
}

func TestAdhocFixRoundStartsFromRetainedResultBranch(t *testing.T) {
	f := newFixFixture(t, false)
	root := f.ProjectRoot
	remote := t.TempDir()
	adhoctest.Git(t, remote, "init", "-q", "--bare")
	adhoctest.Git(t, root, "remote", "add", "origin", remote)
	f.complete(t)
	before := adhoctest.Git(t, root, "remote", "-v")
	n := len(f.engine.Prompts())
	r := f.prior.Result
	f.observe(func(dir string) {
		if len(f.engine.Prompts()) == n && adhoctest.Git(t, dir, "rev-parse", "HEAD") != r.HeadCommit {
			t.Error("wrong start")
		}
		if adhoctest.Git(t, dir, "remote", "get-url", "origin") != filepath.Join(filepath.Dir(dir), "private.git") || adhoctest.Git(t, remote, "for-each-ref") != "" {
			t.Error("changed remote")
		}
	})
	log := filepath.Join(t.TempDir(), "forbidden")
	adhoctest.InstallGitShim(t, func(string) string {
		return "case \" $* \" in *' clone '*'/private.git '*'/execution.git ') ;; *' fetch '*|*' push '*|*' clone '*|*' pull '*) echo forbidden >> '" + log + "'; exit 91;; esac\n"
	})
	svc := dispatch.NewService(f.Deps)
	out, e := svc.Dispatch(f.ctx, f.in)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(f.engine.Prompts()[n], "review text") {
		t.Fatal(f.engine.Prompts()[n])
	}
	if out.Result.BaseCommit != r.HeadCommit || out.Result.RefName == r.RefName || out.Result.HeadCommit == r.HeadCommit {
		t.Fatalf("started at %s want retained %s", out.Result.BaseCommit, r.HeadCommit)
	}
	adhoctest.Git(t, root, "merge-base", "--is-ancestor", r.HeadCommit, out.Result.HeadCommit)
	if adhoctest.Git(t, root, "rev-parse", r.RefName) != r.HeadCommit || adhoctest.Git(t, remote, "for-each-ref") != "" || adhoctest.Git(t, root, "remote", "-v") != before {
		t.Fatal("delivery changed base or remote")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("unexpected remote write or fetch")
	}
	if _, err := svc.Dispatch(f.ctx, f.in); !errors.Is(err, dispatch.ErrDispatchReplay) {
		t.Fatalf("replay: %v", err)
	}
	f.in.FixFeedback += "!"
	if _, err := svc.Dispatch(f.ctx, f.in); !errors.Is(err, admissionstore.ErrConflict) {
		t.Fatalf("changed feedback reused admission: %v", err)
	}
}

func (f *fixFixture) refuse(t *testing.T, reason string) {
	t.Helper()
	before := len(f.policy.Calls)
	_, err := dispatch.NewService(f.Deps).Dispatch(f.ctx, f.in)
	var typed interface{ ReasonCode() string }
	if !errors.As(err, &typed) || typed.ReasonCode() != reason || before != len(f.policy.Calls) {
		t.Fatalf("want %s before reserve, got %v", reason, err)
	}
}

func TestDispatchFixFeedbackBoundaries(t *testing.T) {
	f := newFixFixture(t, false)
	f.complete(t)
	var taskCalls int
	taskCall := f.Adhoc.TaskCall
	f.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		taskCalls++
		return taskCall(ctx, method, raw)
	}
	for _, tc := range []struct {
		name, feedback, wantCode string
	}{
		{"exact_limit", strings.Repeat("a", dispatch.MaxFixFeedback), ""},
		{"over_limit", strings.Repeat("a", dispatch.MaxFixFeedback+1), "FIX_FEEDBACK_INVALID"},
		{"invalid_utf8", "review \xff text", "FIX_FEEDBACK_INVALID"},
		{"whitespace_only", " \n\t ", "FIX_FEEDBACK_INVALID"},
		{"nul", "review\x00text", "FIX_FEEDBACK_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "feedback")
			if err := os.WriteFile(path, []byte(tc.feedback), 0600); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			in := f.in
			in.AdmissionKey = "feedback-boundary-" + tc.name
			in.FixFeedback = string(data)
			beforeCalls, beforeRoots, beforeTaskCalls := len(f.policy.Calls), len(f.engine.Roots()), taskCalls
			out, err := dispatch.NewService(f.Deps).Dispatch(f.ctx, in)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("accepted %d-byte feedback: %v", len(data), err)
				}
				if len(f.policy.Calls) <= beforeCalls || len(f.engine.Roots()) <= beforeRoots {
					t.Fatalf("accepted feedback did not reserve and provision: calls=%v roots=%v", f.policy.Calls, f.engine.Roots())
				}
				return
			}
			var typed interface{ ReasonCode() string }
			if !errors.As(err, &typed) || typed.ReasonCode() != tc.wantCode {
				t.Fatalf("feedback refusal = %v, want typed %s", err, tc.wantCode)
			}
			if len(f.policy.Calls) != beforeCalls || len(f.engine.Roots()) != beforeRoots || taskCalls != beforeTaskCalls || out.RunID != "" {
				t.Fatalf("refusal had effects: calls=%v roots=%v taskCalls=%d run=%q", f.policy.Calls, f.engine.Roots(), taskCalls, out.RunID)
			}
		})
	}
}

func TestAdhocFixRoundRejectsUnsupportedProvider(t *testing.T) {
	f := newFixFixture(t, false)
	f.complete(t)
	f.Adhoc.FixRounds = false
	f.refuse(t, "FIX_PROVIDER_UNSUPPORTED")
}

func TestAdhocFixRoundRejectsForeignResult(t *testing.T) {
	f := newFixFixture(t, false)
	f.complete(t)
	f.in.TaskID = "other"
	f.refuse(t, "FIX_BASE_NOT_TASK_RESULT")
	f.in.TaskID = "item"
	f.in.FixBase = "weft/lease/" + strings.Repeat("f", 32)
	adhoctest.Git(t, f.ProjectRoot, "update-ref", "refs/heads/"+f.in.FixBase, f.prior.Result.HeadCommit)
	f.refuse(t, "FIX_BASE_NOT_TASK_RESULT")
}

func TestAdhocFixRoundRejectsMergedBase(t *testing.T) {
	f := newFixFixture(t, false)
	f.complete(t)
	adhoctest.Git(t, f.ProjectRoot, "merge", "--ff-only", f.prior.Result.HeadCommit)
	f.refuse(t, "FIX_BASE_MERGED")
	adhoctest.Git(t, f.ProjectRoot, "commit", "--allow-empty", "-qm", "later source")
	f.refuse(t, "FIX_BASE_MERGED")
}

func TestAdhocFixRoundRejectsChangedBase(t *testing.T) {
	f := newFixFixture(t, false)
	f.complete(t)
	r := f.prior.Result
	adhoctest.Git(t, f.ProjectRoot, "update-ref", r.RefName, r.BaseCommit, r.HeadCommit)
	f.refuse(t, "FIX_BASE_CHANGED")
}

func TestAdhocFixRoundRejectsMissingBase(t *testing.T) {
	f := newFixFixture(t, false)
	f.complete(t)
	r := f.prior.Result
	adhoctest.Git(t, f.ProjectRoot, "update-ref", "refs/heads/other", r.HeadCommit)
	adhoctest.Git(t, f.ProjectRoot, "update-ref", "-d", r.RefName, r.HeadCommit)
	f.refuse(t, "FIX_BASE_MISSING")
}

func TestAdhocFixRoundStartsFreshEngineSession(t *testing.T) {
	f := newFixFixture(t, true)
	bin, dir := nativecapture.NewNativeCapture(t, `echo "$n" >> result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qam fixture
printf '{"type":"thread.started","thread_id":"session-%s"}\n' "$n"
echo '{"type":"item.completed","item":{"type":"agent_message","text":"done"}}'
echo '{"type":"turn.completed"}'
`)
	reg := iexecutor.NewExecutorRegistry()
	builtins.Register(reg, builtins.Options{Surface: builtins.SurfaceWorker, Verbosity: executor.VerbosityQuiet, LookPath: func(string) (string, error) { return bin, nil }})
	if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "base-model", MaxConcurrent: 1, EnvAllowlist: []string{"PATH", "TMPDIR"}}}); err != nil {
		t.Fatal(err)
	}
	f.Registry = reg
	f.in.Executor = "native"
	f.BootConfig.ExecutorDefaults = reg.ExecutionDefaults()
	f.Adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(reg)
	f.complete(t)
	if adhoctest.ReadRunState(t, f.ProjectRoot, f.prior.RunID).AffinitySessions["beta"].SessionID != "session-2" {
		t.Fatal("missing predecessor session")
	}
	out, err := dispatch.NewService(f.Deps).Dispatch(f.ctx, f.in)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{3, 4} {
		args := strings.Join(nativecapture.NativeArgs(t, dir, n), " ")
		prompt, err := os.ReadFile(nativecapture.CaptureFile(dir, n, "prompt"))
		if err != nil || strings.Contains(args, "resume") || strings.Contains(args+string(prompt), "session-2") {
			t.Fatalf("invocation %d: %s %s %v", n, args, prompt, err)
		}
		var q iexecutor.Quest
		if err := json.Unmarshal(prompt, &q); err != nil {
			t.Fatal(err)
		}
		if n == 3 {
			r := q.Revision
			if r == nil || r.Attempt != 0 || r.GateName != "reviewer_feedback" || len(r.Findings) != 1 || r.Findings[0].Message != f.in.FixFeedback || strings.Count(strings.Join(q.RenderedSections, "\n"), cliexec.RenderFeedbackData(&q)) != 1 {
				t.Fatalf("missing or duplicate review in %s", prompt)
			}
		} else if q.Revision != nil || strings.Contains(string(prompt), f.in.FixFeedback) {
			t.Fatal("review leaked into next stage")
		}
	}
	record := adhoctest.ReadRunState(t, f.ProjectRoot, out.RunID)
	if record.ImportedFrom != "" || record.AffinitySessions["beta"].SessionID != "session-4" {
		t.Fatal("session reuse")
	}
}

func TestAdhocFixRoundRemoteRefChangeRequiresRecovery(t *testing.T) {
	for _, fix := range []bool{false, true} {
		t.Run(fmt.Sprint(fix), func(t *testing.T) {
			f := newFixFixture(t, false)
			if fix {
				f.complete(t)
			}
			other := t.TempDir()
			adhoctest.GitInit(t, other)
			adhoctest.Git(t, other, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "unseen")
			ad := filepath.Join(t.TempDir(), "advertisement")
			if err := os.WriteFile(ad, nil, 0600); err != nil {
				t.Fatal(err)
			}
			adhoctest.Git(t, f.ProjectRoot, "remote", "add", "origin", other)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			script := "#!/bin/sh\ncase \" $* \" in *' ls-remote '*private.git*) exec /bin/cat '" + ad + "';; esac\nexec '" + git + "' \"$@\"\n"
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			f.observe(func(string) {
				tip := adhoctest.Git(t, other, "rev-parse", "HEAD")
				adhoctest.Git(t, other, "update-ref", "refs/heads/new", tip)
				if err := os.WriteFile(ad, []byte(tip+"\trefs/heads/new\n"), 0600); err != nil {
					t.Error(err)
				}
			})
			out, err := dispatch.NewService(f.Deps).Dispatch(f.ctx, f.in)
			var recovery *executor.ExternalEffectRecoveryError
			name, code := dispatch.ClassifyOutcome(out, err)
			if !errors.As(err, &recovery) || recovery.Evidence.ErrorClass != executor.ExternalEffectErrorCommitTargetAbsent || name != "escalated" || code != 3 || recovery.Evidence.Reason != "attribution_unavailable" || !strings.Contains(err.Error(), "EXTERNAL_EFFECT_RECOVERY_REQUIRED") {
				t.Fatalf("outcome %s/%d: %v", name, code, err)
			}
			if name, code := dispatch.ClassifyOutcome(dispatch.DispatchOutcome{}, recovery); name != "recovery_required" || code != 7 {
				t.Fatalf("unreported recovery %s/%d", name, code)
			}
		})
	}
}
