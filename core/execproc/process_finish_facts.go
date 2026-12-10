package execproc

import "context"

// ProcessFinishFacts is the final typed uncertainty history, independent of prose.
type ProcessFinishFacts struct {
	Uncertainty string
	OutageCount uint64
}

type processFinishFactsKey struct{}

func ProcessFinishFactsFromContext(ctx context.Context) (ProcessFinishFacts, bool) {
	facts, ok := ctx.Value(processFinishFactsKey{}).(ProcessFinishFacts)
	return facts, ok
}

func withProcessFinishFacts(ctx context.Context, facts ProcessFinishFacts) context.Context {
	return context.WithValue(ctx, processFinishFactsKey{}, facts)
}

func (t *observedCommand) finishFacts() ProcessFinishFacts {
	t.mu.Lock()
	defer t.mu.Unlock()
	class := "none"
	if t.unknown {
		class = "sticky"
	} else if t.outages > 0 {
		class = "snapshot_unavailable"
	}
	return ProcessFinishFacts{Uncertainty: class, OutageCount: t.outages}
}
