package queuecontract

import "context"

type acquisitionContextKey struct{}
type effectContextKey struct{}
type sessionContextKey struct{}

// WithAcquisition freezes queue-issued identity before execution and fan-in.
// It carries no mutable payload/metadata and survives detached settlement.
func WithAcquisition(ctx context.Context, w WorkLease) context.Context {
	w.Item = WorkItem{Key: w.Item.Key}
	return context.WithValue(ctx, acquisitionContextKey{}, w)
}
func AcquisitionFromContext(ctx context.Context) (WorkLease, bool) {
	w, ok := ctx.Value(acquisitionContextKey{}).(WorkLease)
	return w, ok && w.AcquisitionID != "" && w.Generation != "" && w.ProviderNamespace != "" && w.RepoRoot != ""
}
func WithEffectID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, effectContextKey{}, id)
}
func EffectIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(effectContextKey{}).(string)
	return id
}
func WithSessionID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, id)
}
func SessionIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(sessionContextKey{}).(string)
	return id
}
