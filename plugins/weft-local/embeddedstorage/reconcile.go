package embeddedstorage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/core/transition"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/observation"
	"wefthq.dev/weft/plugins/weft-local/internal/gitstate"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/workspacescope"
	"wefthq.dev/weft/plugins/weft-local/workflows"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

func reconcileError(kind string) error {
	code := transport.ProtocolCodeInvalid
	switch kind {
	case "entity_not_found":
		code = transport.ProtocolCodeNotFound
	case "access_denied":
		code = transport.ProtocolCodeForbidden
	case "snapshot_mismatch":
		code = transport.ProtocolCodeConflict
	case "snapshot_unavailable":
		code = transport.ProtocolCodeInternal
	}
	return daemonproto.ErrorWithKind(code, "release observation refused: "+kind, kind)
}

// ReconcileRelease decodes before any store access. Every operation derives
// its identity from a fresh authorized read, including both runtime probes.
func ReconcileRelease(ctx context.Context, method string, raw json.RawMessage, read func(context.Context, func(storage.Store) error) error) (json.RawMessage, error) {
	var ref entity.Ref
	var observe daemonproto.ReconcileObserveParams
	var runtime daemonproto.ReconcileRuntimeParams
	var err error
	switch method {
	case daemonproto.MethodReconcileSnapshot:
		var p daemonproto.ReconcileSnapshotParams
		p, err = daemonproto.DecodeReconcileSnapshotParams(raw)
		ref = p.Entity
	case daemonproto.MethodReconcileObserveGate:
		observe, err = daemonproto.DecodeReconcileObserveParams(raw)
		ref = observe.Entity
	case daemonproto.MethodReconcileRuntime:
		runtime, err = daemonproto.DecodeReconcileRuntimeParams(raw)
		ref = runtime.Entity
	default:
		return nil, reconcileError("observation_unsupported")
	}
	if err != nil {
		return nil, err
	}
	if ref.Kind != "release" {
		return nil, reconcileError("lifecycle_unsupported")
	}
	var response any
	err = read(ctx, func(store storage.Store) error {
		view, err := releaseSnapshot(ctx, store, ref)
		if err != nil {
			return err
		}
		switch method {
		case daemonproto.MethodReconcileSnapshot:
			response = view.snapshot
		case daemonproto.MethodReconcileRuntime:
			if runtime.Identity != view.snapshot.Identity {
				return reconcileError("snapshot_mismatch")
			}
			response = daemonproto.ReconcileRuntimeResult{
				Identity: runtime.Identity, ProcessOrigin: "fixed", Applicability: "none",
				RuntimeRevision: runtime.Revision, Runs: []daemonproto.RunExpectation{},
			}
		case daemonproto.MethodReconcileObserveGate:
			verdict, err := view.observe(ctx, observe.Observation)
			if err != nil {
				return err
			}
			// V2 deploy carries its decision draft as an informational advisory.
			// A passed observation cannot contain violations or commit annotations.
			r := result.Result{GateName: observe.Gate, Passed: verdict.Passed, Reason: verdict.Reason}
			if !r.Passed {
				r.Violations = verdict.Violations
			}
			response = daemonproto.ReconcileObserveResult{Observation: observe.Observation, Result: r}
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var pe *transport.ProtocolError
		if errors.As(err, &pe) {
			return nil, pe
		}
		return nil, reconcileError("snapshot_unavailable")
	}
	return json.Marshal(response)
}

type releaseView struct {
	snapshot reconcile.Snapshot
	evidence gate.StageOutput
	git      releaseGitState
}

func releaseSnapshot(ctx context.Context, store storage.Store, ref entity.Ref) (releaseView, error) {
	var v releaseView
	// Local single-entity reads are scoped to the selected store. A bound
	// workspace further restricts projects and can change between calls.
	workspace := os.Getenv("WEFT_WORKSPACE")
	var projects []string
	if workspace != "" {
		ws, _ := store.(storage.WorkspaceStore)
		resolved := workspacescope.Resolve(ctx, ws, workspace, scope.Request{})
		if resolved.Code != "" {
			return v, reconcileError("access_denied")
		}
		projects = resolved.ProjectIDs
	}
	rel, err := store.GetRelease(ctx, ref.ID)
	if errors.Is(err, model.ErrNotFound) {
		return v, reconcileError("entity_not_found")
	}
	if err != nil {
		return v, err
	}
	if workspace != "" && !slices.Contains(projects, rel.ProjectID) {
		return v, reconcileError("access_denied")
	}
	if !model.IsReleaseStatus(rel.Status) {
		return v, reconcileError("state_unmapped")
	}
	def, err := cachedReleaseLifecycleDefinition()
	if err != nil {
		return v, err
	}
	yaml := workflows.MustRead(model.ReleaseProcessName)
	s := &v.snapshot
	s.Entity = ref
	s.Current = rel.Status
	s.ProcessName = def.Name
	s.ProcessYAML = string(yaml)
	s.DefinitionSHA256 = fmt.Sprintf("%x", sha256.Sum256(yaml))
	target := observation.Target{ReleaseID: rel.ID, ProjectID: rel.ProjectID}
	seen := map[reconcile.Edge]bool{}
	for _, b := range def.GateBindings {
		edge := reconcile.Edge{From: b.From, To: b.To}
		if seen[edge] {
			continue
		}
		seen[edge] = true
		for i, name := range transition.BoundGates(def, b.From, b.To) {
			if name != observation.GatePlanReview && name != observation.GateReleaseShipped {
				continue
			}
			for _, d := range observation.Declarations([]string{name}, target) {
				d.Edge = edge
				d.BindingIndex = i
				s.Bindings = append(s.Bindings, d)
			}
		}
	}
	if rel.Status == string(model.ReleaseStatusInProgress) {
		v.evidence, err = buildReleaseDeployEvidence(ctx, store, rel.ID, service.ReleaseTransitionIntent{})
		if err != nil {
			return v, err
		}
		v.git, err = v.inspect(ctx)
		if err != nil {
			return v, err
		}
	}
	// updated_at alone misses edits to tasks, dependencies and review rows.
	data, err := json.Marshal([]any{workspace, rel, s.DefinitionSHA256, v.evidence.Data, v.git})
	if err != nil {
		return v, err
	}
	s.Revision = fmt.Sprintf("%x", sha256.Sum256(data))
	return v, nil
}

// A stable inspection failure (for example an unborn HEAD) is deploy
// evidence too. Let release_shipped explain it alongside any task failures.
type releaseGitState struct {
	State           gitstate.State
	InspectionError string
}

func (v releaseView) inspect(ctx context.Context) (releaseGitState, error) {
	var git releaseGitState
	input := v.evidence.Data.(gates.ReleaseDeployInput)
	if input.Resolution.Status != gates.ResolutionResolved || len(input.Resolution.Roots) != 1 {
		return git, nil
	}
	root := input.Resolution.Roots[0]
	state, err := gitstate.Inspect(ctx, root)
	git.State = state
	if err != nil {
		git.InspectionError = err.Error()
	}
	head, err := releasecode.Head(ctx, root)
	if ctx.Err() != nil {
		return git, ctx.Err()
	}
	if head != input.CodeReview.DeployCommit || (err != nil && input.CodeReview.ReadError == "") {
		return git, reconcileError("snapshot_mismatch")
	}
	return git, nil
}

func (v releaseView) observe(ctx context.Context, o reconcile.Observation) (gate.GateResult, error) {
	var zero gate.GateResult
	if err := v.snapshot.CheckObservation(o); err != nil {
		var refusal *reconcile.Refusal
		if errors.As(err, &refusal) {
			return zero, reconcileError(refusal.Reason)
		}
		return zero, err
	}
	if o.Gate != observation.GateReleaseShipped || v.evidence.Data == nil {
		return zero, reconcileError("observation_unsupported")
	}
	verdict, err := runReleaseShippedGate(ctx, v.evidence)
	if err != nil {
		return zero, err
	}
	after, err := v.inspect(ctx)
	if err != nil {
		return zero, err
	}
	if after != v.git {
		return zero, reconcileError("snapshot_mismatch")
	}
	return verdict, nil
}
