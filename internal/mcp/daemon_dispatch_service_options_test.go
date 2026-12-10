package mcp

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

type preparationDeadlineProbe struct {
	deadline time.Time
	calls    int
	stop     error
}

func (p *preparationDeadlineProbe) ValidateRunContract(ctx context.Context) error {
	p.calls++
	p.deadline, _ = ctx.Deadline()
	return p.stop
}

func (p *preparationDeadlineProbe) SubmitTask(context.Context, EnqueueRequest) error {
	return errors.New("unexpected submission after run-contract refusal")
}

// Observe the context delivered by Service preparation, rather than inspecting
// an options value that might never reach dispatch.Deps.
func TestForegroundDispatchPreparationTimeout(t *testing.T) {
	probe := &preparationDeadlineProbe{stop: errors.New("run-contract probe complete")}
	tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(), Enqueuer: probe})
	first := tool.ForegroundDispatchServiceWithOptions(nil, DispatchServiceOptions{PreparationTimeout: 2 * time.Second})
	second := tool.ForegroundDispatchServiceWithOptions(nil, DispatchServiceOptions{PreparationTimeout: 5 * time.Second})

	for _, tc := range []struct {
		name    string
		service *dispatch.Service
		want    time.Duration
	}{
		{"nonzero", first, 2 * time.Second},
		{"zero", tool.ForegroundDispatchServiceWithOptions(nil, DispatchServiceOptions{}), dispatch.DefaultPreparationTimeout},
		{"foreground_default", tool.ForegroundDispatchService(nil), dispatch.DefaultPreparationTimeout},
		{"pool_default", tool.dispatchService(), dispatch.DefaultPreparationTimeout},
		{"second_service", second, 5 * time.Second},
		{"first_service_isolated", first, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe.calls = 0
			probe.deadline = time.Time{}
			before := time.Now()
			_, err := tc.service.PrepareDispatch(context.Background(), dispatch.DispatchInput{
				Placement:    "pool",
				EnqueueInput: dispatch.EnqueueInput{TaskID: "deadline-probe", Executor: "fixture", Target: "cloud"},
			}, dispatch.ConfigSnapshot{})
			after := time.Now()
			if !errors.Is(err, probe.stop) || probe.calls != 1 {
				t.Fatalf("run-contract probe: calls=%d error=%v", probe.calls, err)
			}
			if probe.deadline.Before(before.Add(tc.want)) || probe.deadline.After(after.Add(tc.want)) {
				t.Errorf("preparation deadline offset=%v; want %v (invocation bracket %v)", probe.deadline.Sub(before), tc.want, after.Sub(before))
			}
		})
	}
}
