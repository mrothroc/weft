package dispatch

import (
	"context"
	"fmt"

	"wefthq.dev/weft/internal/worker/consumerliveness"
)

func (s *Service) refuseRedispatchWithoutConsumer(ctx context.Context, task string) error {
	report, err := consumerliveness.Evaluate(ctx, s.deps.ProjectRoot, s.deps.ConsumerLiveness, s.deps.Liveness)
	if err != nil {
		return err
	}
	if report.DispatchAdmitted {
		return nil
	}
	if report.ProjectRoot == "" {
		return fmt.Errorf("cannot redispatch task %s: %s; run weft from inside the project and retry", task, report.Detail)
	}
	remedy := "start a worker daemon (`weft worker start`) for this project and retry"
	if report.State == consumerliveness.StateUnavailable {
		remedy = "the daemon provider must answer worker_liveness before redispatch can proceed"
	}
	return fmt.Errorf("cannot redispatch task %s: no worker daemon is draining the task queue for project %s (daemon provider %s: %s); %s", task, report.ProjectRoot, report.Provider, report.Detail, remedy)
}
