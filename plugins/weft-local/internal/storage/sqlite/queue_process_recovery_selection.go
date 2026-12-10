package sqlite

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type processRecoverySelectionKey struct{}

// WithProcessRecoverySelection carries validated host selection into allocation.
func WithProcessRecoverySelection(ctx context.Context, host public.ProcessHostIdentity) context.Context {
	return context.WithValue(ctx, processRecoverySelectionKey{}, host)
}

func processRecoveryGrantSelection(ctx context.Context) (int, any) {
	host, ok := ctx.Value(processRecoverySelectionKey{}).(public.ProcessHostIdentity)
	if !ok {
		return 0, nil
	}
	raw, err := json.Marshal(host)
	if err != nil {
		return 0, nil
	}
	return 1, string(raw)
}
func (l *SQLiteTaskLeaser) ProcessRecoveryHost(ctx context.Context, ref executor.LeaseRef) (public.ProcessHostIdentity, error) {
	generation, err := positiveProcessGeneration(ref.Generation)
	if err != nil {
		return public.ProcessHostIdentity{}, err
	}
	return processRecoverySelection(ctx, l.db, ref.Token, generation)
}
