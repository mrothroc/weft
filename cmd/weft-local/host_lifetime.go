package main

import (
	"context"
	"time"
	"wefthq.dev/weft/internal/plugin/hostlifetime"
)

func runWithHost(ctx context.Context, fn func(context.Context) error, grace time.Duration) error {
	return hostlifetime.Run(ctx, fn, grace)
}
