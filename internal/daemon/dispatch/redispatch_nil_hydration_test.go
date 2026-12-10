package dispatch_test

import (
	"context"
	"runtime/debug"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// nilQuestHydrator isolates a successful hydration call that violates its
// result contract, after workflow and consumer admission have both succeeded.
type nilQuestHydrator struct{ journal *collaborators }

func (h nilQuestHydrator) Hydrate(context.Context, map[string]any) (*executor.Quest, error) {
	return nil, h.journal.effect("hydrate")
}

func TestRedispatchNilHydration(t *testing.T) {
	for _, name := range []string{"with-session", "without-session"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c := &collaborators{now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
			provider := process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML})
			resolver, err := process.NewProcessResolver(ctx, t.TempDir(), provider)
			if err != nil {
				t.Fatal(err)
			}
			var beginner dispatch.WorkSessionBeginner
			if name == "with-session" {
				beginner = c
			}
			service := dispatch.NewService(dispatch.Deps{
				Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: nilQuestHydrator{journal: c}},
				Enqueuer:  c, EscalationProvider: c, ProcessResolver: resolver,
				WorkSessionBeginner: beginner, EventSubscriber: c, ConsumerLiveness: c,
				ProjectRoot: t.TempDir(), Liveness: consumerliveness.Policy{Now: func() time.Time { return c.now }},
			})
			var prepared *dispatch.PreparedRedispatch
			var prepareErr error
			var panicValue any
			var panicStack []byte
			func() {
				defer func() {
					if panicValue = recover(); panicValue != nil {
						panicStack = debug.Stack()
					}
				}()
				prepared, prepareErr = service.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{})
			}()
			if panicValue != nil {
				t.Fatalf("PrepareRedispatch panicked instead of refusing nil hydration: %v\n%s", panicValue, panicStack)
			}
			if prepared != nil {
				defer prepared.FinalizeSession(ctx)
				_, submitErr := prepared.Submit(ctx)
				if len(c.requests) != 0 {
					t.Fatalf("nil hydration reached submission: task_spec=%s submit_error=%v; expected hydration refusal before reopen/submit", c.requests[0].TaskSpec, submitErr)
				}
				t.Fatalf("nil hydration produced a prepared attempt: prepare_error=%v submit_error=%v", prepareErr, submitErr)
			}
			const wantError = "failed to hydrate task task: hydrator returned no quest"
			if prepareErr == nil || prepareErr.Error() != wantError {
				t.Fatalf("prepare error=%v; want %q", prepareErr, wantError)
			}
			if beginner != nil {
				// Exclusive preliminary ownership (AC8): a reserved unpublished session is conditionally released on failed hydration.
				requireEffects(t, c, "get", "pending", "workflow", "pulse", "begin", "hydrate", "end")
				// Exclusive preliminary ownership (AC8): failed hydration closes only its reserved session, exactly once.
				if len(c.ends) != 1 {
					t.Fatalf("session cleanup=%v; unpublished owned reservation must release once", c.ends)
				}
			} else {
				// Exclusive preliminary ownership (AC8): provider reservations are mandatory even without a legacy beginner.
				requireEffects(t, c, "get", "pending", "workflow", "pulse", "begin", "hydrate", "end")
				// Exclusive preliminary ownership (AC8): failed hydration closes only its reserved session, exactly once.
				if len(c.ends) != 1 {
					t.Fatalf("owned provider reservation cleanup=%v; want one", c.ends)
				}
			}
			if len(c.requests) != 0 {
				t.Fatalf("refused hydration submitted %d requests", len(c.requests))
			}
		})
	}
}
