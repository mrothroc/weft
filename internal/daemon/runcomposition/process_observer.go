package runcomposition

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
)

type durableProcessObserver struct {
	binding executor.LeaseBinding
	host    public.ProcessHostIdentity
	call    PoolCall
}

func durableProcessObserverFactory(call PoolCall) func(context.Context, executor.LeaseBinding) (execproc.ProcessObserver, error) {
	return func(ctx context.Context, b executor.LeaseBinding) (execproc.ProcessObserver, error) {
		if b.Run.Validate() != nil || b.Lease != b.Run.Lease || call == nil {
			return nil, executor.ErrContinuityBindingMismatch
		}
		host, err := procidentity.ProcessHostIdentity(ctx)
		if err != nil {
			return nil, err
		}
		return &durableProcessObserver{b, host, call}, nil
	}
}
func (o *durableProcessObserver) record(ctx context.Context, r public.ProcessLaunchRecord) error {
	p := public.WorkerProcessRecordParams{Version: 1, Binding: o.binding, Host: o.host, Record: r}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err = public.DecodeWorkerProcessRecordParams(raw); err != nil {
		return err
	}
	expected, err := public.DispatchRequestDigest(raw)
	if err != nil {
		return err
	}
	response, err := o.call(ctx, public.MethodWorkerProcessRecord, raw)
	if err != nil {
		return err
	}
	ack, err := public.DecodeWorkerProcessRecordResult(response)
	if err != nil {
		return err
	}
	if ack.Nonce != r.Nonce || ack.Phase != r.Phase || ack.PayloadDigest != expected {
		return errors.New("process launch receipt mismatch")
	}
	return nil
}
func (o *durableProcessObserver) BeforeStart(ctx context.Context, nonce string) error {
	return o.record(ctx, public.ProcessLaunchRecord{Nonce: nonce, Phase: "launch_pending"})
}
func (o *durableProcessObserver) Started(ctx context.Context, id execproc.ProcessIdentity) error {
	e := execproc.ProcessEvidence{Nonce: id.Nonce, Leader: id, Owned: []execproc.ProcessIdentity{id}}
	return o.record(ctx, public.ProcessLaunchRecord{Nonce: id.Nonce, Phase: "running", Evidence: &e})
}
func (o *durableProcessObserver) Finished(ctx context.Context, e execproc.ProcessEvidence) error {
	facts, ok := execproc.ProcessFinishFactsFromContext(ctx)
	if !ok {
		facts.Uncertainty = "sticky"
	}
	return o.record(ctx, public.ProcessLaunchRecord{Nonce: e.Nonce, Phase: "finished", Evidence: &e, Uncertainty: facts.Uncertainty, OutageCount: &facts.OutageCount})
}
