package runcomposition

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

// poolArtifactTransport sends a pool acquisition's artifact requests through
// worker_artifact. The provider fences each under the acquisition's lease
// mutation; the executing author is the provider's authenticated context.
type poolArtifactTransport struct {
	call    PoolCall
	binding executor.LeaseBinding
	author  string
	state   executor.RunStateStore
}

var _ taskcoord.ArtifactTransport = (*poolArtifactTransport)(nil)

func (t *poolArtifactTransport) Route(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	return t.call(ctx, method, params)
}

func (t *poolArtifactTransport) Acquisition() (executor.RunBinding, string, string) {
	return t.binding.Run, t.binding.TaskID, t.author
}

// SendArtifact sends exactly once. A refused or lost lease is definitive; any
// other failure leaves the outcome unknown and is never resent.
func (t *poolArtifactTransport) SendArtifact(ctx context.Context, r executor.ArtifactRequest, feedbackVersion int) (executor.ArtifactAck, error) {
	if b, ok := executor.LeaseBindingFromContext(ctx); !ok || !b.Equal(t.binding) {
		return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
	}
	request, err := json.Marshal(r)
	if err != nil {
		return executor.ArtifactAck{}, err
	}
	b := t.binding
	p := hostproto.WorkerArtifactParams{WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{ExecutionID: b.ExecutionID, Run: &b.Run, Lease: &b.Lease}, Version: 1, ArtifactFeedbackVersion: feedbackVersion, Request: request}
	raw, err := json.Marshal(p)
	if err != nil {
		return executor.ArtifactAck{}, err
	}
	if _, _, err = hostproto.DecodeWorkerArtifactParams(raw); err != nil {
		return executor.ArtifactAck{}, err
	}
	if err = t.journal(ctx, r); err != nil {
		return executor.ArtifactAck{}, err
	}
	unknown := func(err error) error {
		return &executor.ArtifactRecoveryError{Err: executor.ArtifactFailure("ARTIFACT_HOOK_OUTCOME_UNKNOWN", err), OperationKey: r.OperationKey}
	}
	raw, err = t.call(ctx, hostproto.MethodWorkerArtifact, raw)
	if err != nil {
		var protocol *transport.ProtocolError
		if decoded := daemonproto.DecodeLeaseLossError(ctx, err); errors.Is(decoded, executor.ErrLeaseLost) {
			return executor.ArtifactAck{}, decoded
		} else if errors.As(err, &protocol) && protocol.Code == daemonproto.CodeInvalidParams {
			return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_BINDING_INVALID", err)
		}
		return t.inspect(ctx, p, r, unknown(err))
	}
	result, err := hostproto.DecodeWorkerArtifactResult(raw, p, r)
	if err != nil {
		return executor.ArtifactAck{}, &executor.ArtifactRecoveryError{Err: executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", err), OperationKey: r.OperationKey}
	}
	if result.Refusal != "" {
		return executor.ArtifactAck{}, executor.ArtifactFailure(result.Refusal, nil)
	}
	return *result.Ack, nil
}

// journal records the exact sealed prepare or publish request in its in-flight
// visit, through the run's required event sink, before it is sent: if the send
// is uncertain, the intent is the evidence to inspect. A read is not journaled.
func (t *poolArtifactTransport) journal(ctx context.Context, r executor.ArtifactRequest) error {
	if r.Phase == "read" {
		return nil
	}
	intent, err := executor.ArtifactIntent(r)
	if err != nil {
		return err
	}
	current, err := t.state.Load(ctx, t.binding.Run.RunID)
	if err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	_, err = executor.NewSinkRunStateStore(executor.RunEventSessionFromContext(ctx), t.state).Apply(ctx, current.Revision, executor.RunStateMutation{Kind: "artifact_intent", Visit: r.Binding.Visit, Output: intent})
	return err
}

// inspect resolves an uncertain send by reading the provider's exact committed
// receipt once. It never resends: without a receipt the outcome stays unknown.
func (t *poolArtifactTransport) inspect(ctx context.Context, p hostproto.WorkerArtifactParams, r executor.ArtifactRequest, unknown error) (executor.ArtifactAck, error) {
	params, err := json.Marshal(p)
	if err != nil {
		return executor.ArtifactAck{}, errors.Join(unknown, err)
	}
	raw, err := t.call(ctx, hostproto.MethodWorkerArtifactInspect, params)
	if err != nil {
		return executor.ArtifactAck{}, errors.Join(unknown, err)
	}
	found, err := hostproto.DecodeWorkerArtifactInspectResult(raw, p, r)
	if err != nil || !found.Found {
		return executor.ArtifactAck{}, errors.Join(unknown, err)
	}
	if found.Result.Refusal != "" {
		return executor.ArtifactAck{}, executor.ArtifactFailure(found.Result.Refusal, nil)
	}
	return *found.Result.Ack, nil
}
