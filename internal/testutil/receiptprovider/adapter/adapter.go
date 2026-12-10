package receiptadapter

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/testutil/receiptprovider/adapter/observations"
)

// Adapter connects existing fixture observation ports to the shared Provider.
// All authority, replay and fencing state remains in Provider. It never makes
// a tokenless queue primitive into a production authority factory.
type Adapter struct{ *receiptprovider.Provider }

func NewAdapter(submit func(context.Context, dispatch.EnqueueRequest) error, sessions dispatch.WorkSessionBeginner, lifecycle dispatch.DispatchLifecycle) *Adapter {
	hooks := receiptprovider.Hooks{}
	if submit != nil {
		hooks.Submit = observations.Submit(submit, observations.SubmitOptions[dispatch.EnqueueRequest]{Decorate: func(r *dispatch.EnqueueRequest, namespace string) { r.ExpectedDedupNamespaceID = namespace }})
	}
	if sessions != nil {
		hooks = observations.WithSessions(hooks, sessions.BeginWorkSession, sessions.EndWorkSession, observations.SessionOptions{Abandon: true})
	}
	hooks = observations.WithLifecycle(hooks, lifecycle)
	return &Adapter{receiptprovider.New(hooks)}
}
func (p *Adapter) ValidateRunContract(ctx context.Context) error {
	_, err := p.Contract(ctx)
	return err
}
func (p *Adapter) ValidateLifecycleContract(ctx context.Context) error {
	_, err := p.Contract(ctx)
	return err
}
func (p *Adapter) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(p.Provider), nil
}
func (p *Adapter) SubmissionDedupContract(context.Context) (dispatch.SubmissionDedupAttestation, error) {
	return dispatch.SubmissionDedupAttestation{Contract: hostproto.PoolAdmissionDedupContract, NamespaceID: p.Namespace}, nil
}
func (p *Adapter) SubmitTask(context.Context, dispatch.EnqueueRequest) error {
	return daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "fixture requires guarded submission", daemonproto.ErrorKindLifecycleRequired)
}
func (p *Adapter) SubmitDispatch(ctx context.Context, raw json.RawMessage) (hostproto.EnqueueResult, error) {
	params, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	return p.SubmitGuarded(ctx, params)
}

func (p *Adapter) Enqueue(context.Context, dispatch.LocalQueueSpec) error {
	return daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "fixture requires guarded submission", daemonproto.ErrorKindLifecycleRequired)
}
