package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
)

// This independent memory model consumes only the public wire contract.
type schedulerProvider struct {
	current  *daemonproto.SchedulerWorkLease
	serial   int
	state    string
	receipts map[string]daemonproto.SchedulerLifecycleApplyResult
	effects  []conformancetest.SchedulerQueueEffect
	hook     func(daemonproto.SchedulerAcquisition) error
}

func (p *schedulerProvider) grant() daemonproto.SchedulerWorkLease {
	p.serial++
	n := strconv.Itoa(p.serial)
	w := daemonproto.SchedulerWorkLease{Version: 1, Acquisition: daemonproto.SchedulerAcquisition{AcquisitionID: "acquisition-" + n, TaskID: "item", RepoRoot: "/workspace", ProviderNamespace: "scheduler-provider", Lease: daemonproto.SchedulerLeaseRef{Token: "token-" + n, Generation: n}}, LeaseToken: "token-" + n, Item: daemonproto.WorkItem{Key: "item", Kind: "fixture", Payload: json.RawMessage(`{}`)}, ExpiresAt: time.Now().UTC().Add(time.Hour), Attempt: p.serial}
	p.current = &w
	p.state = "leased"
	return w
}
func (p *schedulerProvider) active(a daemonproto.SchedulerAcquisition) bool {
	return p.current != nil && p.current.Acquisition == a
}
func (p *schedulerProvider) update(a daemonproto.SchedulerAcquisition, method string) error {
	p.effects = append(p.effects, conformancetest.SchedulerQueueEffect{Operation: method, Acquisition: a})
	if !p.active(a) {
		if os.Getenv("CONFORMANCE_FAULT") == "scheduler-rollback" {
			p.current = nil
			p.state = "released"
			return nil
		}
		return daemonproto.EncodeSchedulerAcquisitionFencingError(a, "replaced")
	}
	p.current = nil
	p.state = "released"
	return nil
}
func (p *schedulerProvider) apply(v daemonproto.SchedulerLifecycleApplyParams) (any, error) {
	if !p.active(v.Acquisition) && os.Getenv("CONFORMANCE_FAULT") != "scheduler-stale" {
		return nil, daemonproto.EncodeSchedulerAcquisitionFencingError(v.Acquisition, "replaced")
	}
	key := v.Acquisition.AcquisitionID + "/" + v.EffectID
	if prior, ok := p.receipts[key]; ok {
		if prior.Receipt.CommandDigest != v.CommandDigest {
			return nil, daemonproto.Error("CONFLICT", "effect changed")
		}
		return prior, nil
	}
	a := v.Acquisition
	r := daemonproto.SchedulerLifecycleReceipt{Version: 1, AcquisitionID: a.AcquisitionID, TaskID: a.TaskID, ProviderNamespace: a.ProviderNamespace, EffectID: v.EffectID, CommandDigest: v.CommandDigest, AppliedGeneration: a.Lease.Generation, Kind: v.Command.Kind, Result: "applied", AcknowledgedAt: time.Now().UTC()}
	switch v.Command.Kind {
	case "session_begin":
		value := "session-" + a.AcquisitionID
		r.SessionID = &value
	case "workflow_state":
		r.State = v.Command.State
	case "escalate":
		value := "pause-" + a.AcquisitionID
		r.PauseID = &value
	}
	p.state = v.Command.Kind + "/" + v.EffectID
	result := daemonproto.SchedulerLifecycleApplyResult{Version: 1, Acquisition: a, Receipt: r}
	p.receipts[key] = result
	return result, nil
}
func schedulerEvidence(err error) error {
	pe, ok := err.(*transport.ProtocolError)
	if !ok {
		return err
	}
	raw, e := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "scheduler-request", Error: pe})
	if e != nil {
		return e
	}
	pe.CaptureResponseErrorWire(raw, "scheduler-request")
	safe := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
	pe.CopyValidatedErrorEvidence(safe, func(original []byte, id string) bool {
		var r transport.Response
		return jsonstrict.Decode(original, &r) == nil && r.RequestID == id
	})
	return safe
}
func (p *schedulerProvider) invoke(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	req, err := daemonproto.DecodeSchedulerLifecycleRequest(method, raw)
	if err != nil {
		return nil, schedulerEvidence(err)
	}
	var out any
	switch v := req.(type) {
	case daemonproto.DispatchLifecycleContractParams:
		out = daemonproto.SchedulerLifecycleContractResult{Version: 1, Contract: daemonproto.SchedulerLifecycleContract, ProviderNamespace: "scheduler-provider", LeaseIdentity: "token-generation-v1", Receipts: "atomic-effect-v1", Progress: "acquisition-bound-v1", Retention: "authority-lifetime"}
	case daemonproto.SchedulerLeaseParams:
		w := p.grant()
		if p.hook != nil {
			hook := p.hook
			p.hook = nil
			if err = hook(w.Acquisition); err == nil {
				_ = p.update(w.Acquisition, daemonproto.MethodSchedulerNack)
				err = daemonproto.Error("INTERNAL", "injected preparation failure")
			}
		}
		out = w
	case daemonproto.SchedulerLifecycleApplyParams:
		out, err = p.apply(v)
	case daemonproto.SchedulerNackParams:
		err = p.update(v.Acquisition, method)
		out = daemonproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: v.Acquisition, Operation: method, Result: "revoked"}
	case daemonproto.SchedulerLeaseLostParams:
		err = p.update(v.Acquisition, method)
		out = daemonproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: v.Acquisition, Operation: method, Result: "revoked"}
	case daemonproto.SchedulerExtendParams:
		if !p.active(v.Acquisition) {
			err = daemonproto.EncodeSchedulerAcquisitionFencingError(v.Acquisition, "replaced")
		} else {
			p.current.ExpiresAt = p.current.ExpiresAt.Add(v.By)
			out = daemonproto.SchedulerExtendResult{Version: 1, Acquisition: v.Acquisition, ExpiresAt: p.current.ExpiresAt}
		}
	default:
		err = fmt.Errorf("unsupported scheduler request %s", method)
	}
	if err != nil {
		return nil, schedulerEvidence(err)
	}
	return json.Marshal(out)
}
func newSchedulerFixture(t *testing.T) conformancetest.SchedulerFixture {
	t.Helper()
	p := &schedulerProvider{receipts: map[string]daemonproto.SchedulerLifecycleApplyResult{}}
	return conformancetest.SchedulerFixture{
		Invoke: p.invoke,
		Replace: func(_ context.Context, a daemonproto.SchedulerAcquisition) (daemonproto.SchedulerWorkLease, error) {
			if err := p.update(a, daemonproto.MethodSchedulerNack); err != nil {
				return daemonproto.SchedulerWorkLease{}, err
			}
			return p.grant(), nil
		},
		Snapshot: func(context.Context) (json.RawMessage, error) {
			return json.Marshal(struct {
				Current  *daemonproto.SchedulerWorkLease
				State    string
				Receipts map[string]daemonproto.SchedulerLifecycleApplyResult
			}{p.current, p.state, p.receipts})
		},
		FailNextLease: func(_ context.Context, _ conformancetest.SchedulerFailurePhase, hook func(daemonproto.SchedulerAcquisition) error) error {
			p.hook = hook
			return nil
		},
		QueueEffects: func(context.Context) ([]conformancetest.SchedulerQueueEffect, error) {
			return append([]conformancetest.SchedulerQueueEffect(nil), p.effects...), nil
		},
	}
}
