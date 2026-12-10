package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

// handleResolveRunBinding validates saved authority without renewing or acquiring.
func (b *daemonWorkerBackend) handleResolveRunBinding(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	p, err := daemonproto.DecodeWorkerResolveRunBindingParamsForRecovery(raw)
	if err != nil {
		return nil, err
	}
	if err = b.verifyProcessRecoveryHost(ctx, p.ProcessHost); err != nil {
		return nil, err
	}
	ctx, done := b.beginWorkerRequest(ctx)
	defer done()
	return b.resolveVerifiedRunBinding(ctx, p)
}

func (b *daemonWorkerBackend) resolveVerifiedRunBinding(ctx context.Context, p daemonproto.WorkerResolveRunBindingParams) (json.RawMessage, error) {
	fixed := b.requestBinding(ctx)
	b.mu.Lock()
	registered := b.registered
	b.mu.Unlock()
	if !registered {
		return nil, workerProtocolError(daemonproto.CodeNotRegistered, "saved run binding requires registration")
	}
	run, err := fixed.leaser.ResolveRunBinding(ctx, executor.LeaseBinding{ExecutionID: p.ExecutionID, Lease: p.Lease})
	if err != nil {
		return nil, encodeRenewalLoss("run_binding", err)
	}
	version := daemonproto.WorkerBindingContractVersion(run)
	if p.RunContractVersion < version {
		return nil, errors.New("saved worker grant requires its recorded run contract")
	}
	host, err := fixed.leaser.ProcessRecoveryHost(ctx, p.Lease)
	if err == nil && host.DerivationVersion != p.ProcessHost.DerivationVersion {
		return nil, processRecoveryOriginUnverifiable()
	}
	if err != nil || host != p.ProcessHost {
		return nil, errors.New("saved grant process selection mismatch")
	}
	return json.Marshal(daemonproto.WorkerResolveRunBindingResult{RunContractVersion: version, Run: run, ProcessDrainVersion: 1, ProcessHost: host})
}
