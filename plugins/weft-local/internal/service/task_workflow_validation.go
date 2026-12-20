package service

import (
	"fmt"
	"slices"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// ValidateTaskWorkflow checks possible persisted completion sources without
// reading a task. A passive stage can carry an earlier work status to success.
func ValidateTaskWorkflow(valid *ValidatedProcessDefinition) error {
	def := valid.DefinitionCopy()
	intents, err := workflowStateIntents(def)
	if err != nil {
		return fmt.Errorf("correct the workflow roles and status projections: %w", err)
	}
	sm := process.NewStateMachine(def)
	states := sm.States()
	work := def.WorkStates()
	sdlc := isSDLCCompletionShape(def)
	entries := completionEntryStates(def, sdlc)
	type position struct {
		state  string
		status model.TaskStatus
		worked bool
	}
	type step struct {
		position
		origin string
	}
	var queue []step
	seen := map[position]bool{}
	push := func(pos position, origin string) {
		pos.worked = origin != ""
		if !seen[pos] {
			seen[pos] = true
			queue = append(queue, step{pos, origin})
		}
	}
	// Work can also be entered directly through a provider-selected cursor.
	for _, name := range states {
		if work[name] && intents[name] != "" {
			push(position{state: name, status: intents[name]}, name)
		}
	}
	if len(work) == 0 {
		return nil
	}
	// Include the ordinary claim prefix for work without a role of its own.
	enter := func(name string, status model.TaskStatus, origin string) {
		change, allowed := workflowStateDisposition(status, intents[name])
		if !allowed {
			return
		}
		if change {
			status = intents[name]
		}
		if work[name] {
			origin = name
		}
		push(position{state: name, status: status}, origin)
	}
	enter(def.Initial, model.TaskStatusClaimed, "")
	checked := make(map[model.TaskStatus]bool)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range slices.Concat(def.Transitions[cur.state], def.Universal) {
			if !sm.IsLegalTransition(cur.state, next) {
				continue
			}
			target := def.States[next]
			if !target.Terminal {
				enter(next, cur.status, cur.origin)
				continue
			}
			if target.TerminalKind != process.TerminalKindSuccess || !cur.worked || checked[cur.status] {
				continue
			}
			checked[cur.status] = true
			source := string(cur.status)
			if !slices.Contains(entries, source) {
				return fmt.Errorf("work state %q leaves the task in %q without an eligible completion source. Rename the work state to %q and update its references, or declare a reachable nonterminal, unprojected completion state %q with a legal success edge to %q", cur.origin, source, source, source, next)
			}
			if len(completionSuccessCandidates(def, sdlc, source)) == 0 {
				return fmt.Errorf("work state %q leaves the task in %q. Add a legal success transition from %q to %q", cur.origin, source, source, next)
			}
		}
	}
	return nil
}
