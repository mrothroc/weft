package worker

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

var (
	benchmarkWorkerLoop     *WorkerLoop
	benchmarkWorkflowRunner *WorkflowRunner
)

func BenchmarkNewWorkerLoop(b *testing.B) {
	b.ReportAllocs()
	leaser := benchmarkTaskLeaser{}
	reporter := benchmarkTaskSource{}
	lifecycle := benchmarkWorkerLifecycle{}
	factory := benchmarkEngineFactory
	provisioner := benchmarkProvisioner{}
	gateRunner := benchmarkGateRunner{}
	identity := WorkerIdentity{
		WorkerID:    "bench-worker",
		Engines:     []string{"fixture"},
		Labels:      map[string]string{"kind": "widget"},
		MaxParallel: 2,
		Version:     "bench",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkWorkerLoop = NewWorkerLoop(
			leaser,
			reporter,
			lifecycle,
			factory,
			provisioner,
			gateRunner,
			identity,
			2,
			time.Second,
			5*time.Second,
		)
	}
}

func BenchmarkNewWorkflowRunner(b *testing.B) {
	b.ReportAllocs()
	reporter := benchmarkTaskSource{}
	factory := benchmarkEngineFactory
	provisioner := benchmarkProvisioner{}
	gateRunner := benchmarkGateRunner{}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkWorkflowRunner = NewWorkflowRunner(reporter, factory, provisioner, gateRunner)
	}
}

type benchmarkTaskLeaser struct{}

func (benchmarkTaskLeaser) LeaseTask(context.Context) (*executor.TaskLease, error) {
	return nil, executor.ErrNoTasks
}

type benchmarkWorkerLifecycle struct{}

func (benchmarkWorkerLifecycle) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	return RegisterResponse{WorkerID: "bench-worker", Accepted: true}, nil
}

func (benchmarkWorkerLifecycle) Heartbeat(context.Context) (HeartbeatResponse, error) {
	return HeartbeatResponse{OK: true}, nil
}

func (benchmarkWorkerLifecycle) Close() error {
	return nil
}

func benchmarkEngineFactory(string) (executor.RuntimeEngine, error) {
	return benchmarkRuntimeEngine{}, nil
}

type benchmarkRuntimeEngine struct{}

func (benchmarkRuntimeEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, nil
}

type benchmarkProvisioner struct{}

func (benchmarkProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{ID: "bench-workspace", RootDir: "/tmp/weft-bench", TaskID: "bench-task"}, nil
}

func (benchmarkProvisioner) Cleanup(context.Context, *executor.Workspace) error {
	return nil
}

type benchmarkGateRunner struct{}

func (benchmarkGateRunner) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{Accepted: true}, nil
}

type benchmarkTaskSource struct{}

func (benchmarkTaskSource) AckTask(context.Context, string) error {
	return nil
}

func (benchmarkTaskSource) Progress(context.Context, string, int, string) error {
	return nil
}

func (benchmarkTaskSource) Complete(context.Context, string, executor.RunResult) error {
	return nil
}

func (benchmarkTaskSource) Fail(context.Context, string, string) error {
	return nil
}

func (benchmarkTaskSource) Escalate(context.Context, string, executor.EscalationEvent) error {
	return nil
}
