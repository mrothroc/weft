package execproc

import "context"

// WithoutValues preserves cancellation and deadlines while hiding all context
// values, including process observation capabilities. Use it for metadata
// subprocesses that must not consume the enclosing operation's observed launch.
func WithoutValues(ctx context.Context) context.Context {
	return valueFreeContext{ctx}
}

type valueFreeContext struct{ context.Context }

func (valueFreeContext) Value(any) any { return nil }
