package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// handleWorkflowStartState is the plugin-side implementation of the
// status-to-start-state ask (ADR 0015).
//
// # THE RULE IT APPLIES
//
// ADR 0015: a non-empty recorded_state that names a state wins; else a status
// that names a state wins; else the definition's initial state. An empty
// status with no recorded state is the initial state (source=initial), NOT an
// error. A workflow that cannot be resolved is an error.
//
// # WHAT IT DOES NOT DO
//
// The mapping contains NO status table, NO list of SDLC status names, and NO
// switch on "todo"/"needs_design"/etc. Matching is a lookup of the name in
// whatever the RESOLVED definition declares (def.States). A process declaring
// queued/processing/done maps exactly as the bundled software-engineering one
// does, because the rule reads the definition rather than a hardcoded
// vocabulary. (An earlier interim build answered with a distinguishable
// not-implemented sentinel; that sentinel is gone.)
//
// # WHY IT STILL VALIDATES
//
// The request-shape rules (task_id required; status required-but-may-be-empty)
// belong to the protocol, not to the mapping.
//
// status ABSENT (JSON null) is rejected as INVALID_PARAMS: no status means the
// caller did not ask a well-formed question. status PRESENT BUT EMPTY is a
// legitimate non-match and MUST NOT be rejected — a workflow whose vocabulary
// is disjoint from every status reaches here with a status that names no state,
// and ADR 0015 answers that with `source=initial`, not an error.
//
// A missing task carries workflow_start_task_not_found, distinct from a
// decline: "there is no such task" and "the plugin refuses this task's mapping"
// are different answers.
func (b *daemonDispatchMCPBackend) handleWorkflowStartState(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.WorkflowStartStateParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.TaskID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "workflow_start_state requires task_id")
	}
	if p.Status == nil {
		return nil, workerProtocolError("INVALID_PARAMS", "workflow_start_state requires status (absent status is not an empty status)")
	}

	read := func(store storage.Store, task *model.Task) (json.RawMessage, error) {
		status := *p.Status
		definitions := b.processDefinitions
		if schedulerPolicySelection(ctx) != nil || p.AdhocEntryVersion != 0 {
			status = string(task.Status)
			definitions = service.NewWorkflowProcessDefinitionLookup(store, b.root)
		}

		processName, def, err := definitions.ResolveWorkflowStart(ctx, task)
		if err != nil || def.Empty() {
			return nil, workflowStartDefinitionFailure(ctx, p.TaskID, processName, err)
		}

		if p.StageRecoveryVersion != 0 {
			if p.StageRecoveryVersion != 1 || p.AdhocEntryVersion == 0 || p.RecordedState != nil {
				return nil, workerProtocolError("INVALID_PARAMS", "invalid recovery version")
			}
			recovery, e := service.ReviewRecovery(ctx, store, task, def.DefinitionCopy())
			if e != nil {
				return nil, daemonproto.EncodeWorkflowStartStateError(e)
			}
			if recovery != nil {
				mapped, decline := mapWorkflowStartState(def, status, &recovery.Crash.Stage)
				if decline != nil {
					return nil, decline
				}
				return marshalWorkerResult(daemonproto.WorkflowStartStateResult{StageRecoveryVersion: 1, AdhocEntryVersion: p.AdhocEntryVersion, Recovery: recovery, StartState: mapped.StartState, Source: daemonproto.WorkflowStartSourceProviderResume, ProcessName: def.Name()})
			}
		}
		mapping, decline := mapWorkflowStartState(def, status, p.RecordedState)
		if decline != nil {
			return nil, decline
		}
		if p.AdhocEntryVersion != 0 {
			start, err := service.AdhocWorkflowEntry(ctx, store, task, def.DefinitionCopy(), mapping.StartState)
			if err != nil {
				return nil, daemonproto.EncodeWorkflowStartStateError(err)
			}
			if start != mapping.StartState {
				mapping = workflowStartMapping{StartState: start, Source: daemonproto.WorkflowStartSourceProviderResume}
			}
		}
		return marshalWorkerResult(daemonproto.WorkflowStartStateResult{
			StageRecoveryVersion: p.StageRecoveryVersion, AdhocEntryVersion: p.AdhocEntryVersion,
			StartState: mapping.StartState,
			Source:     mapping.Source,
			// The identity of the definition the mapping was made against. The
			// caller compares it with the workflow it is enqueuing so the two ends
			// cannot disagree silently; def.Name is the RESOLVED name, which the
			// loader may take from a tier-1/tier-2 file rather than from the name
			// this handler resolved the task to (processName).
			ProcessName: def.Name(),
		})
	}
	if p.AdhocEntryVersion == 0 {
		return b.withPolicyTask(ctx, p.TaskID, workflowStartTaskFailure, read)
	}
	if p.AdhocEntryVersion != daemonproto.AdhocEntryVersion || p.RecordedState != nil || schedulerPolicySelection(ctx) != nil {
		return nil, workerProtocolError("INVALID_PARAMS", "invalid fresh ad hoc entry request")
	}
	var out json.RawMessage
	err := storage.ReadTx(ctx, b.store, func(tx storage.Store) error {
		task, err := tx.GetTask(ctx, p.TaskID)
		if err != nil || task == nil {
			return workflowStartTaskFailure(ctx, p.TaskID, err)
		}
		if string(task.Status) != *p.Status {
			return daemonproto.ErrorWithKindAndReason(daemonproto.CodeWorkflowStartDeclined, "task status changed during dispatch", daemonproto.ErrorKindWorkflowStartDeclined, daemonproto.DeclineReasonNoReachableEntry)
		}
		out, err = read(tx, task)
		return err
	})
	return out, err
}

func workflowStartDefinitionFailure(ctx context.Context, taskID, processName string, err error) error {
	var project *service.ProjectReadError
	if errors.As(err, &project) || service.TransientDefinitionLoad(err) || errors.Is(err, context.Canceled) {
		return workflowStartReadFailure(ctx, "workflow definition", err)
	}
	// The workflow could not be resolved: there is nothing to map a status
	// against. Naming the process it searched keeps the decline actionable.
	return daemonproto.ErrorWithKindAndReason(
		daemonproto.CodeWorkflowStartDeclined,
		fmt.Sprintf("workflow_start_state could not resolve the workflow for task %s (process %q)", taskID, processName),
		daemonproto.ErrorKindWorkflowStartDeclined,
		daemonproto.DeclineReasonWorkflowUnresolved,
	)
}

func workflowStartTaskFailure(ctx context.Context, taskID string, err error) error {
	if err == nil || errors.Is(err, model.ErrNotFound) {
		return daemonproto.EncodeWorkflowStartStateError(&daemonproto.WorkflowStartTaskNotFoundError{Message: fmt.Sprintf("task %s not found", taskID), Err: err})
	}
	return workflowStartReadFailure(ctx, "task", err)
}

// Only row reads and positively identified temporary loader failures reach here.
// Keep driver diagnostics off the wire and preserve explicit refusals.
func workflowStartReadFailure(ctx context.Context, resource string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		return pe
	}
	if errors.Is(err, model.ErrInvalid) || errors.Is(err, model.ErrForbidden) ||
		errors.Is(err, model.ErrUnauthorized) || errors.Is(err, model.ErrConflict) || errors.Is(err, fs.ErrPermission) {
		return workerProtocolError("INTERNAL", "cannot read "+resource)
	}
	return daemonproto.EncodeWorkflowStartStateError(&daemonproto.WorkflowStartUnavailableError{Message: "temporarily unable to read " + resource, Err: err})
}

// workflowStartMapping is the pure result of the ADR 0015 mapping rule. It is a
// local shape rather than daemonproto.WorkflowStartStateResult so the mapping
// can be unit-tested without the wire package's marshalling concerns.
type workflowStartMapping struct {
	StartState string
	Source     string
}

// mapWorkflowStartState is the whole mapping rule, deliberately PURE: it takes
// the resolved definition plus the request's status/recorded_state and returns
// either a mapping or a decline. Keeping it free of store, context, and wire
// types is what makes the AC1 proof cheap and direct — the handler above is a
// thin shell that resolves the task/definition and marshals this result.
//
// Rule order (ADR 0015, with terminal and late non-work entry refusal):
//
//  1. recorded_state present, non-empty, and names a usable entry state ->
//     that state, source=recorded_state. A recorded state that names a state
//     which is terminal or late non-work DECLINES (reason=no_reachable_entry);
//     one that names no state falls through.
//  2. else status non-empty and names a usable entry state -> that state,
//     source=status_match. A terminal or late non-work state DECLINES
//     (reason=no_reachable_entry); a name that matched but is not a meaningful
//     start is a refusal, not a mapped answer with a flag.
//  3. else the definition's initial state, source=initial — UNLESS the status
//     is non-empty and names no state while being one the plugin does not own,
//     which declines (reason=status_unowned) rather than falling back silently.
//     A terminal or late non-work initial also declines no_reachable_entry.
//
// The nil-defence on def is a programmer-error guard: the handler never calls
// this with a nil definition, having already declined with
// workflow_unresolved. def is a service.ValidatedProcessDefinition, so its
// internal definition is guaranteed to have passed core/process validation and
// cannot be reached for mutation: the premise the dead reachability test rested
// on is enforced by the type.
func mapWorkflowStartState(def *service.ValidatedProcessDefinition, status string, recordedState *string) (workflowStartMapping, *transport.ProtocolError) {
	if def.Empty() {
		return workflowStartMapping{}, daemonproto.ErrorWithKindAndReason(
			daemonproto.CodeWorkflowStartDeclined,
			"workflow_start_state: nil process definition",
			daemonproto.ErrorKindWorkflowStartDeclined,
			daemonproto.DeclineReasonWorkflowUnresolved,
		)
	}

	// Rule 1: a non-empty recorded_state that names a state wins outright — but
	// only if that state is a USABLE ENTRY. A recorded terminal or late non-work
	// state is not a meaningful place to start, exactly as for a status: the
	// ruling does not distinguish the two carriers, so this
	// DECLINES rather than mapping-and-flagging. A recorded state naming NO
	// state still falls through to rule 2.
	if recordedState != nil && *recordedState != "" {
		if _, ok := def.State(*recordedState); ok {
			return startStateFor(def, *recordedState, daemonproto.WorkflowStartSourceRecordedState, status)
		}
	}

	// Rule 2: a non-empty status that names a state. The name MATCHED, so the
	// question is whether that state is a usable entry. A terminal or late
	// non-work state DECLINES: it has no meaningful executor entry. Mapping
	// it anyway and flagging it would keep the dispatch alive and leave the fail-closed work nothing real
	// to refuse on — re-creating the silent-acceptance defect one layer down.
	if status != "" {
		if _, ok := def.State(status); ok {
			return startStateFor(def, status, daemonproto.WorkflowStartSourceStatusMatch, status)
		}
	}

	// Rule 3: the definition's initial state. A non-empty status that reached
	// here named no state, so it is either owned (custom workflow -> initial) or
	// not owned (decline, never a silent fallback).
	if status != "" && !model.IsTaskStatus(status) {
		return workflowStartMapping{}, daemonproto.ErrorWithKindAndReason(
			daemonproto.CodeWorkflowStartDeclined,
			fmt.Sprintf("workflow_start_state: status %q is not owned by this plugin and names no state in process %q; available start states: %s", status, def.Name(), availableEntryStates(def)),
			daemonproto.ErrorKindWorkflowStartDeclined,
			daemonproto.DeclineReasonStatusUnowned,
		)
	}

	// Rule 3 fallback. An OWNED status naming no state answers with the
	// definition's initial state (source=initial), which ADR 0015 states
	// outright and the ruling reaffirms. But if def.Initial is terminal or late,
	// rule 3 has no meaningful answer either — decline rather than return a
	// state the worker will refuse.
	return startStateFor(def, def.Initial(), daemonproto.WorkflowStartSourceInitial, status)
}

// startStateFor returns a mapping for a usable entry or a no_reachable_entry
// decline. Refused entries never become mapped answers carrying warnings;
// the successful wire result keeps its existing shape.
//
// status is carried in for the DIAGNOSTIC only, never for the decision: when
// the offending name arrived as a recorded_state the task status is a
// different string, and a refusal that names only the state leaves the reader
// unable to see what was dispatched. It is rendered even when empty, so the
// message distinguishes "no status was sent" from "the status was the state".
func startStateFor(def *service.ValidatedProcessDefinition, name, source, status string) (workflowStartMapping, *transport.ProtocolError) {
	if !isUsableEntry(def, name) {
		cause := "it is not a declared state"
		if state, ok := def.State(name); ok {
			if state.Terminal {
				cause = "it is terminal"
			} else {
				cause = "it is a non-work entry whose normal continuation reaches a terminal without executor work; move the task explicitly through its lifecycle before dispatching"
			}
		}
		return workflowStartMapping{}, daemonproto.ErrorWithKindAndReason(
			daemonproto.CodeWorkflowStartDeclined,
			fmt.Sprintf("workflow_start_state: state %q in process %q is not a usable entry: %s; task status %q; available start states: %s", name, def.Name(), cause, status, availableEntryStates(def)),
			daemonproto.ErrorKindWorkflowStartDeclined,
			daemonproto.DeclineReasonNoReachableEntry,
		)
	}
	return workflowStartMapping{StartState: name, Source: source}, nil
}

// isUsableEntry reports whether name is a CLEAN ENTRY point: a declared,
// non-terminal state that is not a late non-work entry. A missing name cannot
// be entered, which is the correct answer for the def.Initial() edge
// case even though the other callers only pass names that matched the state set.
//
// Reachability from Initial is distinct from continuation to executor work.
// Every definition that reaches this mapping is a service.ValidatedProcessDefinition,
// a type whose only constructors parse/load AND validate through core/process,
// and whose internal definition is never handed out for mutation (its accessors
// return copies). So the premise this function rests on — a declared state is
// reachable from Initial, and a validated definition cannot be mutated after
// construction — is ENFORCED BY THE TYPE, not by a convention. core/process
// validate() rejects an empty initial state and rejects every orphan state that
// is not reachable from the initial state (it uses core/process reachableStates,
// the same BFS this file used to duplicate), so a declared state is reachable by
// construction and a local BFS could only ever return true — dead code encoding
// the right answer.
//
// ⚠️ RE-CHECK THIS IF THE VALIDATOR CHANGES. If core/process ever stops
// rejecting orphan states or an empty initial, the reachability test has to come
// back; this type is where that decision is fenced, because a definition cannot
// reach the mapping without passing through it.
func isUsableEntry(def *service.ValidatedProcessDefinition, name string) bool {
	state, ok := def.State(name)
	if !ok || state.Terminal {
		return false
	}
	return !isLateNonWorkEntry(def, name)
}

// isLateNonWorkEntry follows the runner's default continuation, not every
// reachable edge. A backward edge that the runner would not take cannot make
// a trailing non-work state an executor entry. Loops and dead ends retain
// their existing runtime behavior; they do not establish this late suffix.
//
// It drives core/process package functions (WorkStates, TerminalStates,
// NewStateMachine, FirstValidTarget), which take a raw *ProcessDefinition, so it
// takes a COPY from the validated carrier's DefinitionCopy(). The carrier's own
// definition is never exposed here either.
func isLateNonWorkEntry(carrier *service.ValidatedProcessDefinition, name string) bool {
	def := carrier.DefinitionCopy()
	if def == nil {
		return false
	}
	work := def.WorkStates()
	if len(work) == 0 || work[name] {
		return false
	}
	terminals := def.TerminalStates()
	if len(terminals) == 0 {
		return false
	}
	sm := coreprocess.NewStateMachine(def)
	visited := make(map[string]bool)
	for !visited[name] {
		visited[name] = true
		state, exists := def.States[name]
		if !exists {
			return false
		}
		if state.Terminal {
			return true
		}
		if work[name] {
			return false
		}
		next, ok := coreprocess.FirstValidTarget(def, sm, name, terminals[0])
		if !ok {
			return false
		}
		name = next
	}
	return false
}

// availableEntryStates renders the usable entries of def --
// the states a dispatch could legally start at -- sorted for determinism so
// a decline diagnostic is reproducible. A definition with no usable entry
// renders "(none)" rather than an empty string, so the diagnostic never
// reads as a truncated message.
func availableEntryStates(def *service.ValidatedProcessDefinition) string {
	if def.Empty() {
		return "(none)"
	}
	states := def.States()
	names := make([]string, 0, len(states))
	for name := range states {
		if !isUsableEntry(def, name) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}
