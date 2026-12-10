//go:build linux || darwin

package runcomposition

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestCompositionStartFailureSynchronousCause(t *testing.T) {
	// The synchronous adapter returns the result of a real failed launch, not
	// a synthetic StartError or a reason parsed from engine output.
	o := &compositionStartupObserver{}
	dir := t.TempDir()
	ctx := cliexec.WithExecutionProcessEvidence(execproc.WithProcessObserver(t.Context(), o))
	result := execproc.Run(ctx, execproc.Spec{Binary: filepath.Join(dir, "absent-engine"), TerminationPolicy: execproc.EngineTermination})
	if result.Err == nil || o.before != 1 || o.finished != 1 || !o.proof.NotStarted {
		t.Fatalf("synchronous launch fixture: result=%+v observer=%+v", result, o)
	}
	engine := compositionStartupEngine(t, processStartFailure{cause: result.Err})
	_, err := engine.Execute(t.Context(), executor.TaskLease{TaskSpec: []byte(`{"task":{"id":"startup"}}`)}, &executor.Workspace{RootDir: dir})
	if !errors.Is(err, result.Err) {
		t.Fatalf("synchronous adapter erased launch cause: got %T %v, want original %T", err, err, result.Err)
	}
	var failure *execproc.StartFailureError
	if !errors.As(err, &failure) {
		t.Fatalf("synchronous adapter lost typed start proof: %v", err)
	}
}

type compositionStartupObserver struct {
	before, finished int
	proof            execproc.ProcessEvidence
}

func (o *compositionStartupObserver) BeforeStart(context.Context, string) error {
	o.before++
	return nil
}
func (*compositionStartupObserver) Started(context.Context, execproc.ProcessIdentity) error {
	return errors.New("unexpected child start")
}
func (o *compositionStartupObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.finished++
	o.proof = e
	return nil
}

func compositionStartupEngine(t *testing.T, adapter iexecutor.Executor) executor.RuntimeEngine {
	t.Helper()
	r := iexecutor.NewExecutorRegistry()
	r.RegisterAdapter("startup", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return adapter, nil })
	if err := r.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "startup", Adapter: "startup"}}); err != nil {
		t.Fatal(err)
	}
	engine, err := EngineFactoryFromRegistry(r)("startup")
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func TestCompositionCLIStartFailureCause(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 99\n")
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	o := &compositionStartupObserver{}
	ctx := execproc.WithProcessObserver(t.Context(), o)
	engine := compositionStartupEngine(t, &cliexec.CLIExecutor{Binary: binary, AdapterKind: "fixture", Stdin: true, Verbosity: executor.VerbosityQuiet, Timeout: executortest.Timeout()})
	_, err := engine.Execute(ctx, executor.TaskLease{TaskSpec: []byte(`{"task":{"id":"startup"}}`)}, &executor.Workspace{RootDir: dir})
	if o.before != 1 || o.finished != 1 || !o.proof.NotStarted || !o.proof.DrainKnown {
		t.Fatalf("wrong CLI bridge launch boundary: %+v", o)
	}
	var failure *execproc.StartFailureError
	if !errors.As(err, &failure) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("full CLI adapter erased typed start cause: %T %v", err, err)
	}
}
