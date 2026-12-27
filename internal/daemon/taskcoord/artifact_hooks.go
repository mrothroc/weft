package taskcoord

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

// ArtifactTransport sends one sealed artifact request under its placement's own
// authority: the ad hoc Adapter journals a task coordination operation; a pool
// acquisition sends it inside the provider's lease mutation. Either way the
// acquisition, not the request, names the executing author.
type ArtifactTransport interface {
	Route(context.Context, string, json.RawMessage) (json.RawMessage, error)
	Acquisition() (run executor.RunBinding, task, author string)
	SendArtifact(ctx context.Context, r executor.ArtifactRequest, feedbackVersion int) (executor.ArtifactAck, error)
}

// ArtifactHooks captures the same validated actor/authority attachment as task
// effects. Neither workflow parameters nor emitted content can choose an actor.
// A restricted stage actor is admitted by the provider, inside its fence, only
// against the run's live RunState visit and observed invocation
// (runstate.ValidateStageBinding); the host adds no second copy of that check.
// Transport defaults to Adapter.
type ArtifactHooks struct {
	Policy    executor.ArtifactStagePlanner
	Adapter   *Adapter
	Transport ArtifactTransport
	Declared  func(context.Context) error
}

func (h ArtifactHooks) transport() ArtifactTransport {
	if h.Transport != nil {
		return h.Transport
	}
	if h.Adapter == nil {
		return nil
	}
	return h.Adapter
}

func (h ArtifactHooks) Contract(ctx context.Context) error {
	_, err := h.contract(ctx)
	return err
}

func (h ArtifactHooks) contract(ctx context.Context) (daemonproto.ArtifactHookContract, error) {
	if h.Declared == nil {
		return daemonproto.ArtifactHookContract{}, executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)
	}
	if err := h.Declared(ctx); err != nil {
		return daemonproto.ArtifactHookContract{}, err
	}
	t := h.transport()
	if t == nil || (h.Transport == nil && h.Adapter.Call == nil) {
		return daemonproto.ArtifactHookContract{}, executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", nil)
	}
	raw, err := t.Route(ctx, daemonproto.MethodArtifactHookContract, json.RawMessage(`{}`))
	if err != nil {
		return daemonproto.ArtifactHookContract{}, executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", err)
	}
	return daemonproto.DecodeArtifactHookContract(raw)
}
func (h ArtifactHooks) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	c, err := h.contract(ctx)
	if err != nil {
		return executor.ArtifactAck{}, err
	}
	t := h.transport()
	run, task, author := t.Acquisition()
	if r.Binding.TaskRef != task || r.Binding.RunID != run.RunID || r.Binding.Attempt != run.Attempt || r.Binding.Generation != run.Lease.Generation {
		return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
	}

	if r.Binding.Actor != author {
		if len(daemonproto.MissingDistinctActorExtensions(c)) != 0 {
			return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_HOOK_VERSION_UNSUPPORTED", nil)
		}
	}

	if !slices.Contains(c.Handlers, r.Hook.Handler) {
		return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_HOOK_UNAVAILABLE", fmt.Errorf("handler unavailable"))
	}
	if a, ok := t.(*Adapter); ok && run.Placement == "adhoc" && r.Phase == "publish" && c.SupportsArtifactEscalation() {
		return a.sendArtifact(ctx, r, c.ArtifactFeedbackVersion(), daemonproto.ArtifactEscalationVersion)
	}
	return t.SendArtifact(ctx, r, c.ArtifactFeedbackVersion())
}

// Route calls the selected owner over the adapter's pinned route.
func (a *Adapter) Route(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	return a.Call(ctx, method, params)
}

// Acquisition is the ad hoc grant and its authenticated task attachment.
func (a *Adapter) Acquisition() (executor.RunBinding, string, string) {
	return a.Grant.Run, a.Grant.TaskRef, a.Binding.ActorID
}

// SendArtifact journals the artifact operation and sends it exactly once.
func (a *Adapter) SendArtifact(ctx context.Context, r executor.ArtifactRequest, feedbackVersion int) (executor.ArtifactAck, error) {
	return a.sendArtifact(ctx, r, feedbackVersion, 0)
}

func (a *Adapter) sendArtifact(ctx context.Context, r executor.ArtifactRequest, feedbackVersion, escalationVersion int) (executor.ArtifactAck, error) {
	command := daemonproto.TaskAdhocCommand{Artifact: &r, ArtifactFeedbackVersion: feedbackVersion, ArtifactEscalationVersion: escalationVersion}
	p, err := a.Request("artifact", command)
	if err != nil {
		return executor.ArtifactAck{}, err
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return executor.ArtifactAck{}, err
	}
	if len(encoded) > executor.MaxArtifactWireBytes {
		return executor.ArtifactAck{}, executor.ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	// Deterministic request/visit key makes exact receipt inspection possible;
	// Adapter journals before sending and never blindly retries an uncertain call.
	p.Operation.OperationID = r.OperationKey
	receipt, err := a.Execute(ctx, p)
	if err != nil {
		if receipt.Phase == "refused" {
			reason := receipt.ArtifactReason
			if reason == "" {
				reason = "ARTIFACT_HOOK_FAILED"
			}
			return executor.ArtifactAck{}, executor.ArtifactFailure(reason, err)
		}
		return executor.ArtifactAck{}, &executor.ArtifactRecoveryError{Err: executor.ArtifactFailure("ARTIFACT_HOOK_OUTCOME_UNKNOWN", err), OperationKey: r.OperationKey}
	}
	if receipt.Artifact == nil {
		return executor.ArtifactAck{}, &executor.ArtifactRecoveryError{Err: executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil), OperationKey: r.OperationKey}
	}
	return *receipt.Artifact, nil
}

func (h ArtifactHooks) PlanArtifactStage(ctx context.Context, s process.State, b executor.ArtifactBinding, r executor.RunState) (executor.ArtifactStagePlan, error) {
	if h.Policy != nil {
		return h.Policy.PlanArtifactStage(ctx, s, b, r)
	}
	if s.ArtifactHook != nil && s.ArtifactHook.Params["execution.source_stage"] != "" {
		return executor.ArtifactStagePlan{}, executor.ArtifactFailure("ARTIFACT_STAGE_POLICY_UNAVAILABLE", nil)
	}
	return executor.ArtifactStagePlan{Mode: "execute"}, nil
}
