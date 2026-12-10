package receiptprovider

import (
	"encoding/json"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type runtimeProcessRecord struct {
	Params public.WorkerProcessRecordParams
	Digest string
}

// recordRuntimeProcess runs under the same snapshot lock as acquisition.
func (p *Provider) recordRuntimeProcess(peer string, raw json.RawMessage) (json.RawMessage, error) {
	request, err := public.DecodeWorkerProcessRecordParams(raw)
	if err != nil {
		return nil, err
	}
	digest, err := public.DispatchRequestDigest(raw)
	if err != nil {
		return nil, err
	}
	r := p.runtime
	for i := range r.Queue {
		q := &r.Queue[i]
		b := request.Binding
		if q.Peer != peer || r.Workers[peer].WorkerID == "" || b.TaskID != q.Lease.TaskID || b.ExecutionID != q.Lease.ExecutionID || b.Lease != q.Lease.Run.Lease || !b.Run.Equal(q.Lease.Run) {
			continue
		}
		if request.Host != q.Lease.ProcessHost || q.Lease.ProcessDrainVersion != public.ProcessDrainRecoveryVersion {
			return nil, public.ErrorWithKind("UNAUTHORIZED", "record origin mismatch", public.ErrorKindProcessRecoveryOriginMismatch)
		}
		ack := public.WorkerProcessRecordResult{Nonce: request.Record.Nonce, Phase: request.Record.Phase, PayloadDigest: digest}
		pending, finished := false, false
		for _, prior := range q.ProcessRecords {
			if prior.Params.Record.Nonce != request.Record.Nonce {
				continue
			}
			if prior.Params.Record.Phase == request.Record.Phase {
				if prior.Digest != digest {
					return nil, refusal("process_hold_conflict")
				}
				ack.Replayed = true
				return json.Marshal(ack)
			}
			pending = pending || prior.Params.Record.Phase == "launch_pending"
			finished = finished || prior.Params.Record.Phase == "finished"
			if prior.Params.Record.Phase == "running" && request.Record.Phase == "finished" && prior.Params.Record.Evidence.Leader != request.Record.Evidence.Leader {
				return nil, refusal("process_hold_conflict")
			}
		}
		if q.State != "leased" || finished || (request.Record.Phase == "launch_pending" && pending) || (request.Record.Phase != "launch_pending" && !pending) {
			return nil, refusal("process_hold_conflict")
		}
		q.ProcessRecords = append(q.ProcessRecords, runtimeProcessRecord{Params: request, Digest: digest})
		if err = p.persist(); err != nil {
			return nil, err
		}
		return json.Marshal(ack)
	}
	return nil, refusal("process_hold_conflict")
}
