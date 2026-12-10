package runcomposition

import (
	"context"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolbackend"
	"wefthq.dev/weft/internal/procidentity"
)

// NewCoreProcessObserverFactory records engine launches in the core pool store.
func NewCoreProcessObserverFactory(port poolbackend.Process) func(context.Context, executor.LeaseBinding) (execproc.ProcessObserver, error) {
	return coreProcessObserverFactory(port, procidentity.ProcessHostIdentity)
}

func coreProcessObserverFactory(port poolbackend.Process, hostIdentity func(context.Context) (daemonproto.ProcessHostIdentity, error)) func(context.Context, executor.LeaseBinding) (execproc.ProcessObserver, error) {
	return func(ctx context.Context, binding executor.LeaseBinding) (execproc.ProcessObserver, error) {
		if binding.Run.Validate() != nil || binding.Lease != binding.Run.Lease {
			return nil, executor.ErrContinuityBindingMismatch
		}
		host, err := hostIdentity(ctx)
		if err != nil {
			return nil, err
		}
		return &durableProcessObserver{binding: binding, host: host, call: port.Call}, nil
	}
}
