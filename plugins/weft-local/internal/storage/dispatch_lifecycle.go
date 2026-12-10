package storage

import (
	"context"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// DispatchLifecycleStore owns writer-fenced effects and immutable evidence.
// The callback runs only for an admitted typed reopen/restore and joins that
// exact transaction; it cannot install or retain the private mutation proof.
type DispatchLifecycleStore interface {
	OpenDispatchLifecycle(context.Context, daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, error)
	ReadDispatchLifecycle(context.Context, daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchLifecycleReadResult, error)
	ApplyDispatchLifecycle(context.Context, daemonproto.DispatchLifecycleApplyParams, func(Store) error) (daemonproto.DispatchLifecycleApplyResult, error)
}
