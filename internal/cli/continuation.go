package cli

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/internal/cli/pluginproxy"
)

func init() { pluginproxy.ContinueAnswer = continueAnswer }
func continueAnswer(ctx context.Context, owner, id, placement string, args json.RawMessage) (json.RawMessage, bool, error) {
	invoker, err := tasksDispatchInvokerFactory()
	if err != nil {
		return nil, false, err
	}
	provider, ok := invoker.(foregroundServiceProvider)
	if !ok {
		return nil, false, nil
	}
	service := provider.ForegroundDispatchService(nil)
	if service == nil {
		return nil, false, nil
	}
	return service.ContinueAnswer(ctx, owner, id, placement, args)
}
