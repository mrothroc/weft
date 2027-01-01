//go:build unix

package dispatch_test

import (
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestUnifiedDispatchPoolPlacement(t *testing.T) {
	svc, c := newService(t)
	out, err := svc.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "pool", EnqueueInput: dispatch.EnqueueInput{TaskID: "task", Executor: "engine", Workflow: "simple-pipeline", Target: "cloud"}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Queue == nil || out.Observation != nil || out.Placement != "pool" || len(c.requests) != 1 || c.requests[0].Run.Placement != "pool" {
		t.Fatalf("unified pool placement changed: %+v", out)
	}
}
