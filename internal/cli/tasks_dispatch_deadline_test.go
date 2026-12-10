package cli

import (
	"bytes"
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
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	receiptadapter "wefthq.dev/weft/internal/testutil/receiptprovider/adapter"
)

func TestTasksDispatchPreparationDeadlineRendering(t *testing.T) {
	const childEnv = "GO_WEFT_DISPATCH_DEADLINE_RENDER_CHILD"
	if witness := os.Getenv(childEnv); witness != "" {
		provider := mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != daemonproto.MethodRunContract {
				return nil, fmt.Errorf("unexpected preparation method %q", method)
			}
			if err := os.WriteFile(witness, []byte("run_contract entered\n"), 0600); err != nil { // #nosec G703 -- Parent test passes its t.TempDir witness path to this reexec child.
				return nil, err
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}, nil)
		tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: filepath.Dir(witness), Enqueuer: provider})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var out bytes.Buffer
		err := runTasksDispatch(ctx, &out, tool, mcp.DispatchParams{TaskID: "deadline-render", Executor: "fixture", Target: "cloud"})
		if err == nil {
			t.Fatal("dispatch unexpectedly succeeded")
		}
		// Use the error after MCP result-text conversion, just as the pool CLI does.
		exitCommandError(err)
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	witness := filepath.Join(t.TempDir(), "collaborator-entry")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, exe, "-test.run=^TestTasksDispatchPreparationDeadlineRendering$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"="+witness)
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err = child.Run()
	if ctx.Err() != nil {
		t.Fatalf("render child did not finish: %v; stderr=%s", ctx.Err(), stderr.String())
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() <= 0 {
		t.Fatalf("want nonzero child exit, got %v; stdout=%s stderr=%s", err, stdout.String(), stderr.String())
	}
	entry, readErr := os.ReadFile(witness)
	if readErr != nil || string(entry) != "run_contract entered\n" {
		t.Fatalf("missing collaborator-entry evidence: %q, %v; stderr=%s", entry, readErr, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Error: ") || !strings.Contains(stderr.String(), context.DeadlineExceeded.Error()) {
		t.Fatalf("deadline wording missing from CLI stderr: %s", stderr.String())
	}
}

func TestTasksDispatchEnqueuePreparationDeadlineRendering(t *testing.T) {
	const childEnv = "GO_WEFT_DISPATCH_ENQUEUE_DEADLINE_CHILD"
	const entry = "guarded enqueue entered\n"
	if witness := os.Getenv(childEnv); witness != "" {
		expire := make(chan struct{})
		queue := receiptadapter.NewAdapter(func(ctx context.Context, _ dispatch.EnqueueRequest) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := os.WriteFile(witness, []byte(entry), 0600); err != nil { // #nosec G703 -- Parent supplies a witness in its private temp directory.
				return err
			}
			close(expire)
			<-ctx.Done()
			return ctx.Err()
		}, nil, nil)
		reg := iexecutor.NewExecutorRegistry()
		reg.RegisterAdapter("noop", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
			return iexecutor.NewMockExecutor(), nil
		})
		if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "noop"}}); err != nil {
			t.Fatal(err)
		}
		deps := mcp.DispatchDeps{Hydrator: dispatchTestHydrator{}}
		tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
			ProjectRoot: filepath.Dir(witness), LocalEnqueuer: mcp.NewLocalEnqueuer(reg, queue),
			DispatchDeps: &deps, ProcessResolver: fixtureresolver.New(t),
		})
		// Fire the host-owned timer at enqueue entry, independent of preparation speed.
		ctx := execproc.WithTimeoutSource(t.Context(), nil, func(arm execproc.TimeoutArm) <-chan struct{} {
			if arm.Owner == "dispatch-preparation" {
				return expire
			}
			return nil
		})
		var out bytes.Buffer
		err := runTasksDispatch(ctx, &out, tool, mcp.DispatchParams{
			TaskID: "deadline-render", Executor: "fixture", Workflow: "simple-pipeline", Force: true,
		})
		if err == nil {
			t.Fatal("dispatch unexpectedly succeeded")
		}
		exitCommandError(err)
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	witness := filepath.Join(t.TempDir(), "enqueue-entry")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, exe, "-test.run=^TestTasksDispatchEnqueuePreparationDeadlineRendering$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"="+witness)
	var stderr bytes.Buffer
	child.Stderr = &stderr
	err = child.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("want child exit 1, got %v; stderr=%s", err, stderr.String())
	}
	got, readErr := os.ReadFile(witness)
	if readErr != nil || string(got) != entry {
		t.Fatalf("missing enqueue-entry evidence: %q, %v; stderr=%s", got, readErr, stderr.String())
	}
	const want = "preparation deadline exceeded (provider lifecycle capability unavailable)"
	if !strings.Contains(stderr.String(), "Error: ") || !strings.Contains(stderr.String(), want) {
		t.Fatalf("child exit %d lacked %q in stderr: %s", exit.ExitCode(), want, stderr.String())
	}
	t.Logf("child exit %d; stderr=%s", exit.ExitCode(), stderr.String())
}
