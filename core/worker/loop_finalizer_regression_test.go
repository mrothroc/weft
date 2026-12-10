package worker

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestWorkerLoopFlatEngineFailureWithoutWorkflowRunner(t *testing.T) {
	f := newWorkflowContractFixture(t)
	f.lease.Workflow = nil
	f.factoryErr = errors.New("engine unavailable")
	loop := f.loop(true, nil)
	loop.workflowRunner = nil
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("flat engine creation failure panicked: %v", recovered)
		}
	}()
	assertHandled(t, loop.runTask(context.Background(), f.lease))
	f.trace.wantReports(t, "fail")
	if !slices.Equal(f.backend.reasons, []string{"ENGINE_CREATION_FAILED: engine unavailable"}) || !slices.Equal(f.backend.committed, []string{"fail"}) {
		t.Fatalf("flat engine creation failure report: reasons=%v committed=%v", f.backend.reasons, f.backend.committed)
	}
	f.evidence(t, false, false)
}
