package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/jsonstrict"
)

const (
	completionCheckpointVersion = 1
	bindingCheckpointVersion    = 2
)

type checkpointBinding struct {
	WorkflowGateBinding
	InputHash string `json:"input_hash"`
}

type completionCheckpoint struct {
	Effort        string              `json:"effort,omitempty"`
	Auto          *automaticProgress  `json:"automatic,omitempty"`
	State         string              `json:"state,omitempty"`
	Bindings      []checkpointBinding `json:"bindings,omitempty"`
	Version       int                 `json:"version"`
	EvaluatedPass *bool               `json:"evaluated_pass"`
}

type workflowCheckpointOutput struct {
	WorkflowGateInput
	CompletionEvidence completionCheckpoint `json:"completion_evidence"`
}

// The saved base always retains the original workspace and raw artifact.
// Only the evaluator receives a rebased root after rehydration.
type restoredCompletion struct {
	effort                   string
	auto                     *automaticProgress
	protected, evaluatedPass bool
	raw                      json.RawMessage
	state                    string
	sequence                 map[string]checkpointBinding
	inputs                   map[string]json.RawMessage
	artifact                 json.RawMessage
	disputeGuard             *executor.GateDisputeGuard
}

func restoreCompletionCheckpoint(cp *executor.GateCheckpoint) (restoredCompletion, error) {
	if cp.DisputeGuard != nil {
		return restoredCompletion{}, &executor.RunStateRecoveryError{Err: errors.New("workflow checkpoint retains an unacknowledged gate dispute guard")}
	}
	invalid := func() (restoredCompletion, error) {
		return restoredCompletion{}, &executor.RunStateRecoveryError{Err: errors.New("workflow checkpoint cannot establish completion evidence")}
	}
	var saved struct {
		WorkflowGateInput
		Artifact json.RawMessage `json:"artifact"`
		Evidence json.RawMessage `json:"completion_evidence"`
	}
	if err := json.Unmarshal(cp.StageOutput, &saved); err != nil {
		if bytes.Contains(cp.StageOutput, []byte(`"completion_evidence"`)) {
			return invalid()
		}
		return restoredCompletion{raw: cp.StageOutput}, nil
	}
	workflow := saved.Root != "" && saved.TaskID == cp.TaskID
	if !workflow && saved.Evidence == nil && saved.Binding == nil {
		return restoredCompletion{raw: cp.StageOutput}, nil
	}
	var evidence completionCheckpoint
	if !workflow || saved.Binding != nil || json.Unmarshal(saved.Evidence, &evidence) != nil || evidence.EvaluatedPass == nil {
		return invalid()
	}
	if saved.Artifact != nil {
		saved.WorkflowGateInput.Artifact = saved.Artifact
	}
	raw, err := json.Marshal(saved.WorkflowGateInput)
	if err != nil {
		return invalid()
	}
	out := restoredCompletion{effort: evidence.Effort, protected: true, evaluatedPass: *evidence.EvaluatedPass, raw: raw, disputeGuard: cp.DisputeGuard}
	if evidence.Version == automaticCheckpointVersion {
		if !evidence.Auto.valid(cp) {
			return invalid()
		}
		out.auto = evidence.Auto
	} else if evidence.Auto != nil {
		return invalid()
	}
	if evidence.Version == completionCheckpointVersion && evidence.Bindings == nil && evidence.State == "" {
		return out, nil
	}
	if (out.auto == nil && evidence.Version != bindingCheckpointVersion) || strings.TrimSpace(evidence.State) == "" || len(evidence.Bindings) != len(cp.GateNames) || len(cp.PassedGates) > len(cp.GateNames) {
		return invalid()
	}
	if jsonstrict.Validate(cp.StageOutput, jsonstrict.WithMaxBytes(len(cp.StageOutput)), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)) != nil ||
		jsonstrict.Decode(saved.Evidence, &evidence, jsonstrict.WithMaxBytes(len(saved.Evidence))) != nil {
		return invalid()
	}
	out.artifact = saved.Artifact
	out.state = evidence.State
	out.sequence = map[string]checkpointBinding{}
	out.inputs = map[string]json.RawMessage{}
	configured := false
	last := -1
	// An omitted index must not decode as occurrence zero.
	var fields struct {
		Bindings []struct {
			Index *int `json:"index"`
		} `json:"bindings"`
	}
	if json.Unmarshal(saved.Evidence, &fields) != nil {
		return invalid()
	}
	for i, b := range evidence.Bindings {
		first := evidence.Bindings[0]
		if fields.Bindings[i].Index == nil || b.Index <= last || b.Gate != cp.GateNames[i] ||
			strings.TrimSpace(b.Gate) == "" || out.inputs[b.Gate] != nil ||
			strings.TrimSpace(b.From) == "" || strings.TrimSpace(b.To) == "" ||
			b.From != first.From || b.To != first.To {
			return invalid()
		}
		last = b.Index
		if out.auto == nil && i < len(cp.PassedGates) && (!cp.PassedGates[i].PermitsAdvance() || cp.PassedGates[i].GateName != b.Gate) {
			return invalid()
		}
		if len(b.Options) > 0 {
			var obj map[string]json.RawMessage
			if json.Unmarshal(b.Options, &obj) != nil || len(obj) == 0 {
				return invalid()
			}
			configured = true
		}
		data, err := json.Marshal(saved.WorkflowGateInput.forBinding(b.WorkflowGateBinding))
		if err != nil || executor.GateInputHash(data) != b.InputHash {
			return invalid()
		}
		out.inputs[b.Gate] = data
		out.sequence[b.Gate] = b
	}
	if out.auto != nil && evidence.Bindings[0].From != out.state {
		return invalid()
	}
	if !configured && out.auto == nil {
		return invalid()
	}
	return out, nil
}

// A new sibling needs a verified sequence anchor. A pending evaluation
// must itself match, even when another member is a valid anchor.
func (r restoredCompletion) verified(cp *executor.GateCheckpoint, scope, runID string) bool {
	anchor := false
	for _, inv := range cp.Invocations {
		b, ok := r.sequence[inv.GateName]
		id := executor.GateInvocationID(scope, cp.TaskID, r.state, b.Gate, b.InputHash, runID)
		if inv.DisputeDigest != "" {
			id = executor.GateInvocationIDWithDispute(scope, cp.TaskID, r.state, b.Gate, b.InputHash, runID, inv.DisputeDigest)
		}
		match := ok && runID != "" && inv.ExplicitRunID == runID && inv.State == r.state &&
			inv.InputHash == b.InputHash &&
			inv.InvocationID == id
		if inv.Status == executor.GateInvocationPending || inv.Status == executor.GateInvocationRunning {
			if !match || !r.pendingMatches(cp, inv) {
				return false
			}
		}
		anchor = anchor || match
	}
	return anchor
}

// SetCheckpointStore attaches an optional CheckpointStore to the WorkflowRunner.
// When set, gate pipeline state is persisted after each gate pass in runWorkStage,
// enabling durable resume after crashes. Must be called before RunWorkflow.
func (w *WorkflowRunner) SetCheckpointStore(store executor.CheckpointStore) {
	w.checkpointStore = store
}

// saveWorkflowCheckpoint persists the current gate pipeline state for a workflow stage.
// passedGates contains the results of gates that have passed so far.
// plan contains the full ordered list of gates being evaluated at this stage.
// Errors are logged but not propagated — checkpointing is best-effort. The
// result is consulted only where identity must be persisted before dispatch.
func (w *WorkflowRunner) saveWorkflowCheckpoint(
	ctx context.Context,
	lease *executor.TaskLease,
	workspace *executor.Workspace,
	passedGates []gate.GateResult,
	output gate.StageOutput,
	retryCount int,
	plan *gateSequencePlan,
) bool {
	if w.checkpointStore == nil || executor.LeaseLossFromContext(ctx) != nil {
		return false
	}

	wsPath := ""
	if workspace != nil {
		wsPath = workspace.RootDir
	}

	// When a workspace dehydrator is configured (e.g. a cloud worker whose
	// local filesystem does not survive container replacement), upload the
	// workspace to durable storage and record the returned URI on the
	// checkpoint so a later resume can rehydrate it. Best-effort: a
	// dehydration failure logs and proceeds with an empty URI rather than
	// failing the checkpoint — local-path resume still works while the
	// process lives.
	workspaceURI := ""
	if w.workspaceDehydrator != nil && wsPath != "" {
		uri, err := w.workspaceDehydrator.Dehydrate(ctx, lease.TaskID, wsPath)
		if err != nil {
			slog.Warn("workflow checkpoint: workspace dehydration failed, saving without workspace_uri",
				"task_id", lease.TaskID, "error", err)
		} else {
			workspaceURI = uri
		}
	}

	invocations := w.invocations.Pending()
	checkpointOutput := output.Data
	input, ok := output.Data.(WorkflowGateInput)
	if plan.needsBindings() && (!ok || w.completion == nil) {
		return false
	}
	if ok && w.completion != nil {
		input.Binding = nil
		evidence := completionCheckpoint{Effort: lease.StageEffort(), Version: completionCheckpointVersion, EvaluatedPass: new(w.completion.evaluatedPass)}
		if plan.needsBindings() {
			evidence.Version = bindingCheckpointVersion
			evidence.State = plan.state
			if plan.auto != nil {
				evidence.Version = automaticCheckpointVersion
				progress := *plan.auto
				progress.Hold = progress.Hold || w.dispute.activeGuard() != nil || w.dispute.requiresEscalation()
				evidence.Auto = &progress
			}
			for _, b := range plan.bindings {
				raw := executor.MarshalStageOutputData(lease.TaskID, input.forBinding(b))
				if len(raw) == 0 {
					return false
				}
				evidence.Bindings = append(evidence.Bindings, checkpointBinding{WorkflowGateBinding: b, InputHash: executor.GateInputHash(raw)})
			}
		}
		checkpointOutput = workflowCheckpointOutput{WorkflowGateInput: input, CompletionEvidence: evidence}
	}
	checkpoint := executor.BuildGateCheckpoint(executor.GateCheckpointParams{
		TaskID:          lease.TaskID,
		LeaseToken:      lease.LeaseToken,
		LeaseGeneration: lease.LeaseGeneration,
		ExecutionID:     lease.ExecutionID,
		WorkspacePath:   wsPath,
		WorkspaceURI:    workspaceURI,
		RequiredEngine:  lease.RequiredEngine,
		Model:           lease.Contract.Model,
		PassedGates:     passedGates,
		StageOutputData: checkpointOutput,
		RetryCount:      retryCount,
		GateNames:       plan.names(),
		Invocations:     invocations,
		DisputeGuard:    w.dispute.activeGuard(),
	})
	if plan.needsBindings() && len(checkpoint.StageOutput) == 0 {
		return false
	}
	if !executor.SaveWorkspaceCheckpointMetered(ctx, w.checkpointStore, checkpoint, w.workspaceRecovery) {
		return false
	}
	w.invocations.Acknowledge(invocations)
	return true
}
