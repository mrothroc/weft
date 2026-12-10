package cli

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestMapPluginWorkerAcquisitionError(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		phase := "task_read"
		if unknown {
			phase = "commit"
		}
		wire := daemonproto.LeaseAcquisitionFailure(phase, "store_busy", unknown)
		mapped := MapPluginWorkerError(context.Background(), wire)
		var facts *daemonproto.LeaseAcquisitionError
		if !errors.As(mapped, &facts) || facts.Phase != phase || facts.Category != "store_busy" {
			t.Fatalf("host lost acquisition classification: %v", mapped)
		}
		if errors.Is(mapped, executor.ErrNoTasks) || errors.Is(mapped, executor.ErrLeaseLost) {
			t.Fatal("grant error acquired no-work/loss semantics")
		}
	}
}
