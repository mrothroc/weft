package service

import (
	"context"
	"errors"
	"slices"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// AdhocWorkflowEntry checks the mapped design path in the caller's read snapshot.
// Reserve will claim the stored status before the first workflow acknowledgment.
func AdhocWorkflowEntry(ctx context.Context, tx storage.Store, task *model.Task, def *process.ProcessDefinition, entry string) (string, error) {
	if !hasDesignStage(def) {
		return entry, nil
	}
	authorEntry := entry == "needs_design"
	switch task.Status {
	case model.TaskStatusTodo, model.TaskStatusNeedsDesign, model.TaskStatusDesignReady, model.TaskStatusReadyForImplementation:
	default:
		if !authorEntry {
			return entry, nil
		}
	}
	ports := designapproval.PortsFromStore(tx)
	design, err := tx.GetDesignByTaskID(ctx, task.ID)
	var approved bool
	if err == nil {
		if design == nil {
			return "", noAdhocEntry()
		}
		evidence, err := designapproval.ResolveDesign(ctx, ports, design)
		if err != nil {
			return "", err
		}
		approved = evidence.ApprovalValid
		if !approved && design.Status == string(model.DesignStatusApproved) {
			return "", noAdhocEntry()
		}
	} else if !errors.Is(err, model.ErrNotFound) {
		return "", err
	}

	intents, err := workflowStateIntents(def)
	if err != nil {
		return "", err
	}
	_, authorAllowed := workflowStateDisposition(model.TaskStatusClaimed, intents["needs_design"])
	// A mapped initial stage runs after claim. Only a suggestion to move
	// the task to needs_design requires that status to be claimable.
	if authorEntry && !approved {
		if !authorAllowed {
			return "", noAdhocEntry()
		}
		return entry, nil
	}
	canSuggestDesign := authorAllowed && claimsForAdhoc(def, "needs_design")
	if !supportsAdhocImplementation(def, intents) {
		return "", noAdhocEntry()
	}
	if approved {
		if !claimsForAdhoc(def, string(task.Status)) {
			return "", &daemonproto.WorkflowEntryDeclinedError{EntryState: entry, WorkingEntryState: "todo", ApprovedRevision: designArtifactRevision(design)}
		}
	} else if task.Status != model.TaskStatusTodo {
		if design == nil && canSuggestDesign {
			return "", &daemonproto.WorkflowEntryDeclinedError{EntryState: entry, WorkingEntryState: "needs_design"}
		}
		return "", noAdhocEntry()
	}
	if evidence, err := designapproval.EvaluateRequired(ctx, tx, ports, task.ID); err != nil {
		if design == nil && canSuggestDesign && evidence.Rule == "approved_design_required" && errors.Is(err, model.ErrInvalid) {
			return "", &daemonproto.WorkflowEntryDeclinedError{EntryState: entry, WorkingEntryState: "needs_design"}
		}
		return "", err
	}
	return "todo", nil
}

func noAdhocEntry() error {
	return daemonproto.ErrorWithKindAndReason(daemonproto.CodeWorkflowStartDeclined, "no usable ad hoc design entry", daemonproto.ErrorKindWorkflowStartDeclined, daemonproto.DeclineReasonNoReachableEntry)
}

func hasDesignStage(def *process.ProcessDefinition) bool {
	author := def.States["needs_design"]
	return author.ExecutorAction == "design" && author.ArtifactHook != nil && author.ArtifactHook.Handler == "design.store_review"
}

func claimsForAdhoc(def *process.ProcessDefinition, name string) bool {
	state := def.States[name]
	return state.Claimable && state.ClaimTarget == "claimed"
}

// Follow the runner's normal successors through the checked implementation edge.
func supportsAdhocImplementation(def *process.ProcessDefinition, intents map[string]model.TaskStatus) bool {
	work := def.States["in_progress"]
	terminals := def.TerminalStates()
	if len(terminals) == 0 || def.Initial != "todo" || !claimsForAdhoc(def, "todo") || work.ExecutorAction != "implement" ||
		work.Execution != nil && (work.Execution.SessionAffinity != "" || work.Execution.IndependentOf != "") ||
		!slices.Contains(MatchingPreconditionChecks(def.Preconditions, "claimed", "in_progress"), designapproval.RequiredCheckName) {
		return false
	}
	sm := process.NewStateMachine(def)
	status := model.TaskStatusClaimed
	from := ""
	for _, state := range []string{"todo", "claimed", "in_progress"} {
		if from != "" {
			next, ok := process.FirstValidTarget(def, sm, from, terminals[0])
			if !ok || next != state {
				return false
			}
		}
		changed, allowed := workflowStateDisposition(status, intents[state])
		if !allowed {
			return false
		}
		if changed {
			status = intents[state]
		}
		from = state
	}
	return status == model.TaskStatusInProgress
}

func (s *TaskService) failAdhocTask(ctx context.Context, task *model.Task, c TaskClaimClearIntent) (*model.Task, error) {
	if s.workflowDefinitions == nil {
		return s.FailTask(ctx, task.ID, c)
	}
	def, err := s.workflowDefinitions.ProcessDefinitionForTask(ctx, task)
	if err != nil {
		return nil, err
	}
	if !hasDesignStage(def) || !claimsForAdhoc(def, "ready_for_implementation") {
		return s.FailTask(ctx, task.ID, c)
	}
	intents, err := workflowStateIntents(def)
	if err != nil {
		return nil, err
	}
	if !supportsAdhocImplementation(def, intents) {
		return s.FailTask(ctx, task.ID, c)
	}
	approval, err := designapproval.ResolveCurrent(ctx, designapproval.PortsFromStore(s.inTransaction), task.ID)
	if err != nil {
		return nil, err
	}
	if !approval.ApprovalValid {
		return s.FailTask(ctx, task.ID, c)
	}
	m := fixedClaimClear(model.TaskStatusReadyForImplementation, c)
	m.writeHistory = true
	return s.mutateTask(ctx, task.ID, m)
}
