//go:build unix

package worker

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

type capabilityProcessObserver struct{ owner string }

func (*capabilityProcessObserver) BeforeStart(context.Context, string) error { return nil }
func (*capabilityProcessObserver) Started(context.Context, execproc.ProcessIdentity) error {
	return nil
}
func (*capabilityProcessObserver) Finished(context.Context, execproc.ProcessEvidence) error {
	return nil
}

func TestRunCapabilitiesAttachProcessObserver(t *testing.T) {
	for _, owner := range []string{"first", "second"} {
		observer := &capabilityProcessObserver{owner: owner}
		lease := executor.TaskLease{Run: fixtureRun(owner, "epoch"), LeaseToken: owner, LeaseGeneration: "epoch", TaskID: owner, ExecutionID: owner}
		runner := NewRunOnceExecutor(RunOnceConfig{CapabilityFactory: func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error) {
			return RunExecutionCapabilities{ProcessObserver: observer}, nil
		}})
		if err := runner.attachRunCapabilities(t.Context(), lease); err != nil {
			t.Fatal(err)
		}
		if runner.config.ProcessObserver != observer {
			t.Fatal("per-acquisition process observer was dropped or replaced")
		}
	}
}

func TestRunCapabilitiesDoNotOverwriteAdhocObserver(t *testing.T) {
	original := &capabilityProcessObserver{owner: "adhoc"}
	replacement := &capabilityProcessObserver{owner: "pool"}
	ctx := execproc.WithProcessObserver(t.Context(), original)
	runner := NewRunOnceExecutor(RunOnceConfig{CapabilityFactory: func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error) {
		return RunExecutionCapabilities{ProcessObserver: replacement}, nil
	}})
	if err := runner.attachRunCapabilities(ctx, executor.TaskLease{}); err == nil {
		t.Fatal("factory was allowed to overwrite the ad hoc observer")
	}
	if !execproc.HasProcessObserver(ctx) {
		t.Fatal("existing observer was removed")
	}
}
