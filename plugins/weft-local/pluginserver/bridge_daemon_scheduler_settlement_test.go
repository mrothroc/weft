package pluginserver

import (
	"context"
)

type settlementBridgeSessions struct{}

func (settlementBridgeSessions) UpdateProgress(context.Context, string) error { return nil }
func (settlementBridgeSessions) EndSession(context.Context, string) error     { return nil }
