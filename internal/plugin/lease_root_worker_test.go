//go:build unix

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/worker"
)

type rootWorkerSource struct {
	executor.TaskSource
	worker.TaskLeaser
}

func (rootWorkerSource) AckTask(context.Context, string) error                            { return nil }
func (rootWorkerSource) Progress(context.Context, string, int, string) error              { return nil }
func (rootWorkerSource) Complete(context.Context, string, executor.RunResult) error       { return nil }
func (rootWorkerSource) Fail(context.Context, string, string) error                       { return nil }
func (rootWorkerSource) Escalate(context.Context, string, executor.EscalationEvent) error { return nil }
func (rootWorkerSource) RenewLease(_ context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	now := time.Now()
	return worker.LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(4 * time.Second)}, nil
}

type rootWorkerFixture struct {
	Bootstrap coreplugin.LeaseRootBootstrap
	Value     coreplugin.LeaseRootContext
	Root      string
}
type rootWorkerEngine struct{ bootstrap coreplugin.LeaseRootBootstrap }

type rootRetainedProvisioner struct{ executor.Provisioner }

func (rootRetainedProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }

type rootProbeEngine struct {
	check func(context.Context, *executor.Workspace)
}

func (e rootProbeEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.check(ctx, ws)
	return gate.StageOutput{Data: "fixture"}, nil
}

func TestLeaseRootWorkerTerminal(t *testing.T) {
	r, err := NewLeaseRootRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	bootstrap, err := r.Bootstrap("fixture")
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "synthetic-worker-lease", Generation: "1"}
	lease := executor.TaskLease{Run: executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref}, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "execution", TaskID: "task", TaskSpec: json.RawMessage(`{}`), LeaseTimeout: 4 * time.Second, RequiredEngine: "fixture", Contract: executor.TaskContract{WorkspaceMode: "tmpdir"}}
	var value coreplugin.LeaseRootContext
	var root string
	engine := rootProbeEngine{check: func(ctx context.Context, ws *executor.Workspace) {
		captured := coreplugin.LeaseRootFromContext(ctx)
		if captured == nil {
			t.Fatal("missing host reference")
		}
		value = *captured
		value.Audience = bootstrap.Audience
		root = ws.RootDir
		p, err := bootstrap.Verify(ctx, value, root)
		if err != nil {
			t.Fatal(err)
		}
		p.Close()
	}}
	source := rootWorkerSource{}
	runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: source, Provisioner: rootRetainedProvisioner{executor.NewTmpdirProvisioner()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }})
	_, err = runner.RunOnce(coreplugin.WithLeaseRootRegistrar(t.Context(), r), worker.RunInput{Lease: lease, Authority: source, RenewalCadence: 200 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	if _, err := os.Stat(root); err != nil {
		t.Fatal("normal-end test reclaimed root")
	}
	if p, err := bootstrap.Verify(t.Context(), value, root); err == nil {
		p.Close()
		t.Fatal("completed worker root retained authority")
	}
}

type rootRevokingSource struct {
	rootWorkerSource
	revoke <-chan struct{}
}

func (s rootRevokingSource) RenewLease(ctx context.Context, ref executor.LeaseRef) (worker.LeaseRenewal, error) {
	select {
	case <-s.revoke:
		return worker.LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: "execution", TaskID: "task", Lease: ref, Reason: executor.LeaseLossOwnerMismatch}}
	default:
		return s.rootWorkerSource.RenewLease(ctx, ref)
	}
}

func TestLeaseRootWorkerLoss(t *testing.T) {
	for _, event := range []string{"lease_loss", "abort"} {
		t.Run(event, func(t *testing.T) {
			r, err := NewLeaseRootRegistry()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			bootstrap, err := r.Bootstrap("fixture")
			if err != nil {
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: "synthetic-worker-lease", Generation: "1"}
			lease := executor.TaskLease{Run: executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref}, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "execution", TaskID: "task", TaskSpec: json.RawMessage(`{}`), LeaseTimeout: 4 * time.Second, RequiredEngine: "fixture", Contract: executor.TaskContract{WorkspaceMode: "tmpdir"}}
			parent, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			revoke := make(chan struct{})
			source := rootRevokingSource{revoke: revoke}
			var value coreplugin.LeaseRootContext
			var root string
			engine := rootProbeEngine{check: func(ctx context.Context, ws *executor.Workspace) {
				captured := coreplugin.LeaseRootFromContext(ctx)
				if captured == nil {
					t.Fatal("missing worker reference")
				}
				value = *captured
				value.Audience = bootstrap.Audience
				root = ws.RootDir
				p, err := bootstrap.Verify(ctx, value, root)
				if err != nil {
					t.Fatal(err)
				}
				defer p.Close()
				if event == "abort" {
					cancel()
				} else {
					close(revoke)
				}
				<-ctx.Done()
			}}
			runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: source, Provisioner: executor.NewTmpdirProvisioner(), EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }})
			_, err = runner.RunOnce(coreplugin.WithLeaseRootRegistrar(parent, r), worker.RunInput{Lease: lease, Authority: source, RenewalCadence: 20 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
			if err == nil {
				t.Fatal("interrupted worker reported completion")
			}
			if event == "lease_loss" && !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("lost authority was not preserved: %v", err)
			}
			defer func() { _ = os.RemoveAll(root) }()
			if _, err := os.Stat(root); err != nil {
				t.Fatal("loss control reclaimed workspace")
			}
			if p, err := bootstrap.Verify(t.Context(), value, root); err == nil {
				p.Close()
				t.Fatal("interrupted worker root retained authority")
			}
		})
	}
}

func (e rootWorkerEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	value := coreplugin.LeaseRootFromContext(ctx)
	if value == nil {
		return gate.StageOutput{}, fmt.Errorf("provisioned worker root was not registered")
	}
	value.Audience = e.bootstrap.Audience
	if err := json.NewEncoder(os.Stdout).Encode(rootWorkerFixture{e.bootstrap, *value, ws.RootDir}); err != nil {
		return gate.StageOutput{}, err
	}
	<-ctx.Done()
	return gate.StageOutput{}, context.Cause(ctx)
}

// This is a real RunOnce worker with its real LeaseHandle and renewal pump,
// running in another OS process. Only the coordinator and engine are fixtures.
func TestLeaseRootKilledWorker(t *testing.T) {
	if os.Getenv("WEFT_ROOT_KILL_HELPER") == "1" {
		r, err := NewLeaseRootRegistry()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		bootstrap, err := r.Bootstrap("fixture")
		if err != nil {
			t.Fatal(err)
		}
		ref := executor.LeaseRef{Token: "synthetic-worker-lease", Generation: "1"}
		lease := executor.TaskLease{Run: executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref}, LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "execution", TaskID: "task", TaskSpec: json.RawMessage(`{}`), LeaseTimeout: 4 * time.Second, RequiredEngine: "fixture", Contract: executor.TaskContract{WorkspaceMode: "tmpdir"}}
		source := rootWorkerSource{}
		runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: source, Provisioner: executor.NewTmpdirProvisioner(), EngineFactory: func(string) (executor.RuntimeEngine, error) { return rootWorkerEngine{bootstrap}, nil }})
		_, err = runner.RunOnce(coreplugin.WithLeaseRootRegistrar(t.Context(), r), worker.RunInput{Lease: lease, Authority: source, RenewalCadence: 200 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
		t.Fatalf("worker returned before kill: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestLeaseRootKilledWorker$")
	cmd.Env = append(os.Environ(), "WEFT_ROOT_KILL_HELPER=1", "TMPDIR="+t.TempDir())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	fixtureCh := make(chan rootWorkerFixture, 1)
	errCh := make(chan error, 1)
	go func() {
		var fixture rootWorkerFixture
		if err := json.NewDecoder(stdout).Decode(&fixture); err != nil {
			errCh <- err
			return
		}
		fixtureCh <- fixture
	}()
	var fixture rootWorkerFixture
	select {
	case fixture = <-fixtureCh:
	case err := <-errCh:
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		waited = true
		t.Fatalf("worker bootstrap: %v %s", err, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatal("worker never reached its engine")
	}
	defer func() {
		_ = os.Remove(fixture.Bootstrap.Address)
		_ = os.Remove(filepath.Dir(fixture.Bootstrap.Address))
	}()
	permit, err := fixture.Bootstrap.Verify(t.Context(), fixture.Value, fixture.Root)
	if err != nil {
		t.Fatalf("live worker control: %v", err)
	}
	defer permit.Close()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waited = true
	// A new host must reclaim a dead incarnation, while retaining live ones.
	replacement, err := NewLeaseRootRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	if _, err := os.Lstat(filepath.Dir(fixture.Bootstrap.Address)); !os.IsNotExist(err) {
		t.Fatalf("startup retained killed host control directory: %v", err)
	}
	select {
	case <-permit.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("permit survived killed worker")
	}
	for _, afterExpiry := range []bool{false, true} {
		if afterExpiry {
			// No renewal can extend the last four-second grant after SIGKILL.
			timer := time.NewTimer(4 * time.Second)
			<-timer.C
		}
		if _, err := os.Stat(fixture.Root); err != nil {
			t.Fatal("workspace reaped before replay control")
		}
		p, err := fixture.Bootstrap.Verify(t.Context(), fixture.Value, fixture.Root)
		if err == nil {
			p.Close()
			t.Fatalf("replay accepted after killed worker (after expiry=%v)", afterExpiry)
		}
	}
}
