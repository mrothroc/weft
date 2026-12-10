package cli

import (
	"context"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/event"
	"wefthq.dev/weft/internal/plugin"
)

func completionEscalationObserver(manager *plugin.PluginManager, daemon *plugin.ComponentRouter) func(string, string) error {
	router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(manager), manager.ComponentBindings("escalations"), daemon.ValidateBindings)
	notifier := event.NewCloudEscalationNotifier(completionEscalationRouter{router: router})
	return func(task, reason string) error {
		ctx, cancel := context.WithTimeout(context.Background(), executor.TerminalDrainBudget)
		defer cancel()
		return notifier.NotifyEscalation(ctx, event.EscalationNotification{
			TaskID: task, Question: "The provider refused completion. Inspect the retained result before continuing.",
			ContextSummary: reason, EscalatedAt: timefmt.Format(time.Now().UTC()),
		})
	}
}

type completionEscalationRouter struct{ router *plugin.ComponentRouter }

// Always attempt the pinned route so a missing provider is reported as a
// delivery failure by the router.
func (completionEscalationRouter) HasEscalationProvider() bool { return true }

func (r completionEscalationRouter) RouteEscalation(ctx context.Context, request *event.EscalationRouteRequest) error {
	response, err := r.router.RouteEscalation(ctx, &plugin.Request{
		Type: plugin.TypeRequest, Method: request.Method, Params: request.Payload, RequestID: uuid.NewString(),
	})
	if err != nil {
		return err
	}
	_, err = daemonproto.DecodeDaemonResponse(request.Method, response)
	return err
}
