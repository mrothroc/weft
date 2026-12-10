package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// The gated-dispatch protocol wire contract (scheduler_evaluate_transition +
// the param/result structs, including the neutral TransitionSubject the host
// sends — only kind/id/status cross the wire; the plugin reloads canonical
// task data from its own store) is the shared declaration in
// internal/daemon/daemonproto — imported by this handler AND the host neutral
// PreconditionRouter driver (internal/cli/daemon_transition_plugin_backend.go)
// so the two sides cannot drift.

// daemonDispatchBackend serves the gated-dispatch precondition protocol from
// inside the plugin process. It owns a process.PreconditionRegistry populated
// with the canonical weft-local SDLC preconditions (via
// runtimeinit.NewPreconditionRegistry — the single source of the precondition
// logic, shared with the in-process runtime-init path) closed over the plugin's
// own store. It is the server-side mirror of the host's neutral
// process.PreconditionRouter driver.
//
// scheduler_evaluate_transition is precondition-ONLY: it does NOT apply the
// transition, run gates, or own state-machine edge legality. Those remain
// host-side in process.Orchestrator (which keeps edge checks, gate-binding
// semantics, hints, GateNames, and escalation policy). Only store-backed
// precondition execution crosses the wire — see
// docs/daemon-scheduler-protocol.md.
type daemonDispatchBackend struct {
	registry  *process.PreconditionRegistry
	taskStore storage.TaskStore
}

// newDaemonDispatchBackend constructs the backend from the plugin's open store.
// It reuses the SAME store the storage/scheduler handlers use (single DB opener
// invariant) so all processes see one schema version against one file.
func newDaemonDispatchBackend(p *weftlocal.Plugin) (*daemonDispatchBackend, error) {
	// p.Store() already returns the concrete plugin storage.Store, so the
	// store is passed straight through to the precondition registry. The
	// precondition closures assert the opaque provider to the concrete
	// storage interfaces they need (StatusLogStore, ReviewResultStore,
	// ReleaseStore), reusing the EXACT fail-closed logic the in-process
	// path uses.
	store := p.Store()
	taskStore, ok := store.(storage.TaskStore)
	if !ok {
		return nil, errors.New("daemon dispatch backend: plugin store does not satisfy TaskStore")
	}

	registry, err := runtimeinit.NewPreconditionRegistry(store)
	if err != nil {
		return nil, fmt.Errorf("daemon dispatch backend: build precondition registry: %w", err)
	}

	return &daemonDispatchBackend{
		registry:  registry,
		taskStore: taskStore,
	}, nil
}

// RegisterDaemonDispatchHandlers wires the gated-dispatch handlers onto the
// "daemon" component. Returns ["daemon"] for InitResponse merge. A construction
// failure is returned as an error so the plugin process exits cleanly at boot
// (cmd/weft-local/main.go) instead of unwinding a panic stack from a
// subprocess, consistent with RegisterDaemonSchedulerHandlers.
func RegisterDaemonDispatchHandlers(r *Registry, p *weftlocal.Plugin) ([]string, error) {
	b, err := newDaemonDispatchBackend(p)
	if err != nil {
		return nil, fmt.Errorf("RegisterDaemonDispatchHandlers: %w", err)
	}

	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodSchedulerEvaluateTransition, b.handleEvaluateTransition)

	return []string{daemonproto.ComponentDaemon}, nil
}

// handleEvaluateTransition runs the requested precondition checks for a
// host-validated transition candidate, plugin-side, against the plugin's own
// store. It reloads the canonical task from storage so the store-backed checks
// (release_in_progress needs the task's ReleaseID; approved_design_if_required
// reads the task's status-history + review results by ID) operate on
// authoritative data, not host-supplied fields.
//
// Outcomes:
//   - allow=true: every requested check passed (or no checks requested).
//   - allow=false: the FIRST failing check, with its reason + violation. This
//     mirrors the in-process Orchestrator, which stops at the first failure.
//   - UNKNOWN_PRECONDITION: a requested check is not registered (host process
//     YAML references a check the plugin cannot evaluate — a config/contract
//     mismatch, not a business denial).
//   - NOT_FOUND: the subject task cannot be loaded.
//   - INVALID_PARAMS / INTERNAL: malformed request / store failure.
func (b *daemonDispatchBackend) handleEvaluateTransition(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.EvaluateTransitionParams
	if err := decodeWorkerParams(params, &p); err != nil {
		return nil, err
	}
	if p.Subject.ID == "" {
		return nil, workerProtocolError("INVALID_PARAMS", "subject.id is required")
	}

	// Reload canonical task data — the precondition closures need the real
	// row (release_in_progress reads Raw.(*model.Task).ReleaseID).
	task, err := b.taskStore.GetTask(ctx, p.Subject.ID)
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return nil, workerProtocolError("NOT_FOUND", fmt.Sprintf("task %s not found", p.Subject.ID))
		}
		return nil, workerProtocolError("INTERNAL", fmt.Sprintf("load task %s: %v", p.Subject.ID, err))
	}

	subject := process.TransitionSubject{
		ID:     task.ID,
		Status: string(task.Status),
		Raw:    task,
	}

	checked := make([]string, 0, len(p.Checks))
	for _, check := range p.Checks {
		fn, lookupErr := b.registry.Lookup(p.ProcessName, check)
		if lookupErr != nil {
			return nil, workerProtocolError("UNKNOWN_PRECONDITION",
				fmt.Sprintf("precondition %q is not registered for process %q", check, p.ProcessName))
		}
		checked = append(checked, check)
		if checkErr := fn(ctx, subject); checkErr != nil {
			// Business denial — first failing check wins, mirroring the
			// in-process Orchestrator. The fail-closed precondition logic
			// (missing store wrapping model.ErrInvalid) surfaces here as a
			// denial reason, NOT a protocol error, so the host blocks the
			// transition exactly as the in-process path would.
			return marshalWorkerResult(daemonproto.EvaluateTransitionResult{
				Allow:  false,
				Reason: checkErr.Error(),
				Violations: []coreresult.Violation{{
					Type:        "precondition_failed",
					Description: checkErr.Error(),
					Severity:    "high",
				}},
				Checked:              checked,
				EdgeChecked:          false,
				PreconditionsChecked: true,
				GatesChecked:         false,
			})
		}
	}

	return marshalWorkerResult(daemonproto.EvaluateTransitionResult{
		Allow:                true,
		Reason:               "",
		Violations:           nil,
		Checked:              checked,
		EdgeChecked:          false,
		PreconditionsChecked: true,
		GatesChecked:         false,
	})
}
