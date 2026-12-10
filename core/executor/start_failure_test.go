//go:build linux || darwin

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
)

type runtimeStartObserver struct {
	cancel                    context.CancelFunc
	before, started, finished int
	proof                     execproc.ProcessEvidence
}

func (o *runtimeStartObserver) BeforeStart(context.Context, string) error {
	o.before++
	if o.cancel != nil {
		o.cancel()
	}
	return nil
}
func (o *runtimeStartObserver) Started(context.Context, execproc.ProcessIdentity) error {
	o.started++
	return errors.New("unexpected engine launch")
}
func (o *runtimeStartObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.finished++
	o.proof = e
	return nil
}

type runtimeStartProbe struct{}

func (runtimeStartProbe) Capture(context.Context, int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{}, errors.New("unexpected capture after no-start")
}
func (runtimeStartProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) { return nil, nil }

type runtimeStartEngine struct {
	binary        string
	localCancel   bool
	calls         int
	observer      runtimeStartObserver
	cause         error
	localDeadline bool
}

func (e *runtimeStartEngine) Execute(ctx context.Context, _ TaskLease, _ *Workspace) (gate.StageOutput, error) {
	e.calls++
	launch, cancel := context.WithCancel(ctx)
	defer cancel()
	if e.localCancel {
		e.observer.cancel = cancel
	}
	if e.localDeadline {
		var expire context.CancelFunc
		launch, expire = context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer expire()
	}
	launch = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(launch, &e.observer), runtimeStartProbe{})
	result := execproc.Run(launch, execproc.Spec{Binary: e.binary, TerminationPolicy: execproc.EngineTermination})
	e.cause = result.Err
	return gate.StageOutput{}, result.Err
}

type runtimeStartSource struct {
	stubTaskSource
	fails int
}

func (s *runtimeStartSource) Fail(ctx context.Context, token, reason string) error {
	s.fails++
	return s.stubTaskSource.Fail(ctx, token, reason)
}

type runtimeStartProvisioner struct {
	stubProvisioner
	root string
}

func (p *runtimeStartProvisioner) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return &Workspace{ID: "startup", RootDir: p.root}, nil
}

func TestRuntimeStartFailureSettlesOnce(t *testing.T) {
	for _, mode := range []string{"launch_cancelled", "launch_deadline", "missing_executable", "permission", "invalid_configuration"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			want := "LAUNCH_CONTEXT_CANCELLED"
			switch mode {
			case "missing_executable":
				binary = filepath.Join(dir, "absent")
				want = "START_EXECUTABLE_NOT_FOUND"
			case "permission":
				binary = dir
				want = "START_PERMISSION_DENIED"
			case "invalid_configuration":
				binary = filepath.Join(dir, "invalid-format")
				if err := os.WriteFile(binary, []byte("invalid executable format\n"), 0700); err != nil {
					t.Fatal(err)
				}
				want = "START_CONFIGURATION_INVALID"
			}
			// Core cannot import the host's fake-agent helper. The cancellation
			// fixture names this test binary but cancels before Start; the other
			// fixtures are deliberately invalid exec inputs, never agent CLIs.
			engine := &runtimeStartEngine{binary: binary, localCancel: mode == "launch_cancelled", localDeadline: mode == "launch_deadline"}
			source := &runtimeStartSource{}
			prov := &runtimeStartProvisioner{root: dir}
			runner := newRuntime(prov, engine, &stubGateRunner{}, source)
			runner.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
			err = runner.Run(t.Context())
			o := engine.observer
			if o.before != 1 || o.started != 0 || o.finished != 1 || !o.proof.NotStarted || !o.proof.DrainKnown {
				t.Fatalf("wrong failed-Start boundary: %+v cause=%v", o, engine.cause)
			}
			var handled *HandledRunError
			if source.fails != 1 || !source.failed || source.completed || source.escalated || engine.calls != 1 || !errors.As(err, &handled) {
				t.Fatalf("qualified start failure did not settle once: fails=%d calls=%d complete=%v escalate=%v handled=%v err=%v", source.fails, engine.calls, source.completed, source.escalated, handled != nil, err)
			}
			if !strings.Contains(source.failReason, want) {
				t.Errorf("neutral start reason=%q, want %s", source.failReason, want)
			}
			if mode == "launch_cancelled" && !strings.Contains(source.failReason, context.Canceled.Error()) {
				t.Errorf("sanitized terminal diagnostic lost cancellation text: %q", source.failReason)
			}
			if mode == "launch_deadline" && !strings.Contains(source.failReason, context.DeadlineExceeded.Error()) {
				t.Errorf("sanitized terminal diagnostic lost deadline text: %q", source.failReason)
			}
			if !errors.Is(err, engine.cause) {
				t.Errorf("handled terminal lost original start cause: %v", err)
			}
			if strings.Contains(source.failReason, binary) {
				t.Errorf("private executable path leaked into neutral diagnostic: %s", source.failReason)
			}
		})
	}
}

func TestManagedEffectSettlesProvenStartFailureWithoutPostcheck(t *testing.T) {
	_, ws := resultFixture(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", remote)
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
	start := &runtimeStartEngine{binary: filepath.Join(t.TempDir(), "absent")}
	path := filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName)
	engine := NewExecutorEngine(func(ctx context.Context, lease TaskLease, root string) (<-chan AdapterEvent, error) {
		if _, err := ResolveManagedWorkspaceGit(ctx, root); err != nil {
			t.Fatal(err)
		}
		record, err := readWorktreeRecord(path)
		if err != nil || record.ExternalEffect.Status != "pending" {
			t.Fatalf("missing durable pending record before launch: %+v, %v", record, err)
		}
		_, cause := start.Execute(ctx, lease, ws)
		var failure *execproc.StartFailureError
		if !errors.As(cause, &failure) || !noStartEvidence(failure.Proof()) || !errors.Is(cause, os.ErrNotExist) {
			t.Fatalf("fixture did not produce a proven start failure: %v", cause)
		}
		// An unrelated destination outage after the attempt cannot change
		// whether this invocation started a process.
		if err := os.Rename(remote, remote+".offline"); err != nil {
			t.Fatal(err)
		}
		return nil, cause
	})
	ctx := WithAttemptDrain(t.Context())
	_, err := executeObservedFixture(ctx, ctx, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	if errors.As(err, &recovery) || StartFailureDiagnostic(ctx, err) == nil || !errors.Is(err, start.cause) {
		t.Errorf("proven start failure was replaced instead of preserved: %v", err)
	}
	record, err := readWorktreeRecord(path)
	if err != nil || record.ExternalEffect.Status != "unchanged" || record.ExternalEffect.PostDigest != record.ExternalEffect.BaselineDigest {
		t.Fatalf("no-start evidence did not settle the pending record: %+v, %v", record, err)
	}
	if err := CheckExternalEffectsSettled(ctx, ws, ws.ManagedIdentity.Lease); err != nil {
		t.Fatal(err)
	}
}

func TestStartFailureCauseRetainsSanitizedText(t *testing.T) {
	const private = "/private/engine-with-\"quote\""
	for _, cause := range []error{
		context.Canceled,
		context.DeadlineExceeded,
		&os.PathError{Op: "fork/exec", Path: private, Err: syscall.EACCES},
		&os.PathError{Op: "chdir", Path: private, Err: syscall.EACCES},
		&exec.Error{Name: private, Err: exec.ErrNotFound},
		fmt.Errorf("launch %q: %w", private, &os.PathError{Op: "fork/exec", Path: private, Err: syscall.EACCES}),
	} {
		t.Run(fmt.Sprintf("%T/%v", cause, cause), func(t *testing.T) {
			called := false
			ctx := WithDiagnosticSanitizer(t.Context(), func(text string) string { called = true; return "sanitized: " + text })
			got := startFailureCause(ctx, cause)
			quoted := strconv.Quote(private)
			if !called || strings.Contains(got, private) || strings.Contains(got, quoted[1:len(quoted)-1]) {
				t.Fatalf("start cause bypassed sanitizer or leaked private path: %q", got)
			}
			for _, text := range []string{"context canceled", "context deadline exceeded", "permission denied", "executable file not found"} {
				if strings.Contains(cause.Error(), text) && !strings.Contains(got, text) {
					t.Fatalf("sanitized start cause lost useful text %q: %q", text, got)
				}
			}
		})
	}
}
