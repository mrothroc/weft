package storage

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// DispatchAdmissionStore supplies the entire guarded queue ingress and its
// actual durable capability. Absence never permits a legacy submission.
type DispatchAdmissionStore interface {
	SubmitDispatch(context.Context, json.RawMessage, ...DispatchAdmissionPolicy) (hostproto.EnqueueResult, error)
	DispatchAcceptanceContract(context.Context) (daemonproto.DispatchLifecycleContractResult, error)
}

// DispatchAdmissionPolicy evaluates fresh plugin facts under the existing
// acceptance writer. It cannot publish a queue row or confer grant authority.
type DispatchAdmissionPolicy func(context.Context, Store, *model.Task) error
