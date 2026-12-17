package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runstate"
)

type continuation struct {
	plan     daemonproto.ContinuationPlan
	start    executor.ParkedStart
	decision executor.ResumeDecision
}
type continuationKey struct{}

func continuing(ctx context.Context) *continuation {
	c, _ := ctx.Value(continuationKey{}).(*continuation)
	return c
}

func frozenExecution(r admissionstore.Record) (DispatchInput, *executor.WorkflowSpec, error) {
	var frozen struct {
		Input    DispatchInput
		Workflow *executor.WorkflowSpec
		Request  EnqueueRequest
	}
	if err := json.Unmarshal(r.FrozenRequest, &frozen); err != nil {
		return DispatchInput{}, nil, err
	}
	input, w := frozen.Input, frozen.Workflow
	if r.Run.Placement == "pool" {
		q := frozen.Request
		input = DispatchInput{Placement: "pool", EnqueueInput: EnqueueInput{TaskID: q.TaskID, Executor: q.RequiredEngine, Model: q.Contract.Model, ExecutorOptions: q.Contract.ExecutorOptions}}
		w = (*executor.WorkflowSpec)(q.Workflow)
	}
	if w == nil || input.Executor == "" || input.TaskID == "" || input.Placement != r.Run.Placement {
		return input, nil, executor.ErrContinuityBindingMismatch
	}
	return input, w, nil
}

// PlanContinuation is evaluated independently by the host and the provider.
// Only the pinned project root selects the journal, run state and repository.
func PlanContinuation(ctx context.Context, root string, src daemonproto.ContinuationSource, dest string) (daemonproto.ContinuationPlan, executor.ParkedStart, DispatchInput, error) {
	var start executor.ParkedStart
	var input DispatchInput
	p := daemonproto.ContinuationPlan{Source: src, Placement: dest, Transfer: executor.ParkLegacy}
	db := filepath.Join(root, ".weft", "daemon.db")
	e := src.Evidence
	r, err := NewService(Deps{ProjectRoot: root}).journal().ParkedAdmission(ctx, e.RunID, true)
	if err != nil {
		return p, start, input, err
	}
	input, w, err := frozenExecution(r)
	if err != nil || input.TaskID != src.TaskID || r.Run.Placement != e.Placement || fmt.Sprintf("%x", sha256.Sum256([]byte(w.ProcessYAML))) != e.DefinitionSHA256 {
		return p, start, input, executor.ErrContinuityBindingMismatch
	}
	def, err := process.ParseProcessYAML([]byte(w.ProcessYAML))
	if err != nil {
		return p, start, input, err
	}
	if _, ok := def.States[src.Cursor]; !ok || !def.WorkStates()[src.Origin] {
		return p, start, input, executor.ErrContinuityBindingMismatch
	}
	p.SettingsDigest = r.Digest
	common, err := executor.WorktreeCommonDirectory(ctx, root)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256([]byte(common))) != e.CommonSHA256 {
		return p, start, input, executor.ErrContinuityBindingMismatch
	}
	ref := executor.WorkspaceResultRef{RepositoryCommonDir: common, Branch: src.Branch, HeadCommit: src.Head, BaseCommit: e.BaseCommit}
	if !executor.ValidParkResult(ref) {
		return p, start, input, executor.ErrContinuityBindingMismatch
	}
	if err = executor.ValidateWorkspaceResultRef(ctx, &ref); err != nil {
		return p, start, input, err
	}
	if err = executor.ValidateManagedStartResult(ctx, root, &ref); err != nil {
		return p, start, input, err
	}
	if e.Mode == executor.ExecutionStaged {
		state, digest, err := runstate.New(db).ParkedSource(ctx, src, root)
		if err != nil {
			return p, start, input, err
		}
		p.Visit = uint64(len(state.StageVisits))
		p.SourceRevision = state.Revision
		p.SourceDigest = digest
		start.SourceAuthor = state.Context.AuthorRef
		p.Transfer = executor.ParkContext
		if dest != "adhoc" || e.Placement != "adhoc" {
			p.Transfer = executor.ParkProvenance
			for _, st := range def.States {
				if len(st.Outputs) != 0 || st.Execution != nil && (st.Execution.SessionAffinity != "" || st.Execution.IndependentOf != "") {
					return p, start, input, executor.ErrContinuityHandoffUnavailable
				}
			}
		}
	}
	start.SourceRunID = e.RunID
	start.TaskID = src.TaskID
	start.Origin = src.Origin
	start.Cursor = src.Cursor
	start.DefinitionSHA256 = e.DefinitionSHA256
	start.Transfer = p.Transfer
	start.SourceRevision = p.SourceRevision
	start.Result = ref
	start.AuthorizationDigest, err = daemonproto.ContinuationPlanDigest(p)
	input.Placement = dest
	input.Workflow = w.ProcessName
	input.Prompt = ""
	input.Force = false
	input.Root = ""
	if dest == "adhoc" {
		input.Root = root
	} else {
		input.RunTimeout = nil
		input.CommitIdentity = config.CommitIdentity{}
	}
	return p, start, input, err
}

func CheckContinuationBinding(ctx context.Context, root string, b daemonproto.ContinuationBinding, p daemonproto.ContinuationPlan) error {
	r, err := NewService(Deps{ProjectRoot: root}).journal().ParkedAdmission(ctx, b.RunID, false)
	if err != nil {
		return err
	}
	input, w, err := frozenExecution(r)
	if err != nil || input.TaskID != p.Source.TaskID || w.StartState != p.Source.Cursor || fmt.Sprintf("%x", sha256.Sum256([]byte(w.ProcessYAML))) != p.Source.Evidence.DefinitionSHA256 || r.Run.PredecessorRunID != p.Source.Evidence.RunID || r.Run.Placement != p.Placement || b.Placement != p.Placement || b.ProviderKey != r.ProviderAdmissionKey || b.AdmissionDigest != r.Digest {
		return executor.ErrContinuityBindingMismatch
	}
	return nil
}

func (s *Service) continuationCall(ctx context.Context, p daemonproto.RunContinuationParams) (daemonproto.RunContinuationResult, error) {
	var result daemonproto.RunContinuationResult
	if err := s.checkAdmissionBinding(); err != nil {
		return result, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return result, err
	}
	if _, err = daemonproto.DecodeRunContinuationParams(raw); err != nil {
		return result, err
	}
	raw, err = s.deps.Adhoc.TaskCall(ctx, daemonproto.MethodRunContinuationV1, raw)
	if err != nil {
		return result, err
	}
	return daemonproto.DecodeRunContinuationResult(raw, p)
}

// ContinueAnswer returns handled=false only for a non-negotiated request.
func (s *Service) ContinueAnswer(ctx context.Context, owner, id, dest string, args json.RawMessage) (json.RawMessage, bool, error) {
	a := s.deps.Adhoc
	if a == nil || !a.Continuation || a.TaskOwner != owner || a.TaskCall == nil {
		return nil, false, nil
	}
	root := s.deps.ProjectRoot
	identity := daemonproto.ContinuationIdentity{Version: 1, Operation: "inspect", RequestID: id, Actor: "operator", Scope: root}
	req := daemonproto.RunContinuationParams{ContinuationIdentity: identity, Arguments: args}
	inspection, err := s.continuationCall(ctx, req)
	if err != nil {
		return nil, true, err
	}
	if inspection.Terminal == "unavailable" {
		return nil, false, nil
	}
	if inspection.Terminal != "" {
		return nil, true, ErrAnswerConflict
	}
	src := *inspection.Source
	if dest == "" {
		dest = src.Evidence.Placement
	}
	if src.Owner != owner || !slices.Contains(inspection.Placements, dest) {
		return nil, true, executor.ErrContinuityHandoffUnavailable
	}
	plan, start, input, err := PlanContinuation(ctx, root, src, dest)
	if err != nil {
		return nil, true, err
	}
	req.Operation = "commit"
	req.Plan = &plan
	req.PlanDigest = start.AuthorizationDigest
	grant, err := s.continuationCall(ctx, req)
	if err != nil {
		return nil, true, err
	}
	c := &continuation{plan: plan, start: start}
	ctx = context.WithValue(ctx, continuationKey{}, c)
	input.AdmissionKey = "continuation-" + grant.Authorization.Reference
	cfg, err := s.SnapshotConfig()
	if err != nil {
		return nil, true, err
	}
	prepared, err := s.PrepareDispatch(ctx, input, cfg)
	if err != nil {
		return nil, true, err
	}
	defer prepared.FinalizeSession(ctx)
	r := prepared.admission
	if prepared.pool != nil {
		r = prepared.pool.admission
	}
	binding := daemonproto.ContinuationBinding{Authorization: *grant.Authorization, RunID: r.Run.RunID, ProviderKey: r.ProviderAdmissionKey, Placement: dest, AdmissionDigest: r.Digest}
	req = daemonproto.RunContinuationParams{ContinuationIdentity: identity, Binding: &binding}
	req.Operation = "bind"
	if _, err = s.continuationCall(ctx, req); err != nil {
		return nil, true, err
	}
	req.Operation = "inspect_bound"
	bound, err := s.continuationCall(ctx, req)
	if err != nil {
		return nil, true, err
	}
	c.decision = *bound.Decision
	c.start.TargetRunID = binding.RunID
	c.start.DecisionID = c.decision.ID
	c.start.DecisionType = c.decision.DecisionType
	_, err = prepared.Submit(ctx)
	return grant.Receipt, true, err
}

var ErrAnswerConflict = errors.New("decision already settled")

// GuardWorkspace must wrap the derived factory too, before lease scoping.
type guardedStart struct {
	executor.LeaseWorkspaceProvisioner
	original  executor.ManagedStartProvisioner
	authority *adhoclease.Store
	grant     adhoclease.Grant
}

func (g guardedStart) WithManagedStart(ref executor.WorkspaceResultRef) (executor.LeaseWorkspaceProvisioner, error) {
	next, err := g.original.WithManagedStart(ref)
	if err != nil {
		return nil, err
	}
	return g.authority.GuardWorkspace(g.grant, next), nil
}

func recordedCursor(ctx context.Context) *string {
	if c := continuing(ctx); c != nil {
		return &c.start.Cursor
	}
	return nil
}
func ContinuationActor(start executor.ParkedStart, target string) string {
	if start.Transfer == executor.ParkContext {
		return start.SourceAuthor
	}
	return "adhoc-" + target
}
