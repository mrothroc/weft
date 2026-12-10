// Package gitland implements the local provider's conditional Git updates.
package gitland

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type Provider struct {
	project string
	inputs  runtimepath.Inputs
}

func New(project string, inputs runtimepath.Inputs) *Provider {
	return &Provider{project: project, inputs: inputs}
}

func refuse(reason wire.GitLandReason, message string) *transport.ProtocolError {
	code := transport.ProtocolCodeConflict
	switch reason {
	case wire.GitLandSourceUnavailable, wire.GitLandTargetUnavailable:
		code = transport.ProtocolCodeNotFound
	case wire.GitLandFailed, wire.GitLandWriteUnconfirmed, wire.GitLandCleanupUnconfirmed:
		code = transport.ProtocolCodeInternal
	}
	return &transport.ProtocolError{Code: code, Message: message, Details: map[string]any{"error_kind": string(reason)}}
}

type operation struct {
	project   string
	directory string
}

func (p *Provider) open(ctx context.Context, scope wire.GitLandScope) (operation, func() error, error) {
	var op operation
	if !filepath.IsAbs(p.project) || !filepath.IsAbs(scope.Project) || hasGitRedirect(p.inputs.Environment) {
		return op, nil, wire.Error(transport.ProtocolCodeForbidden, "git land requires an unredirected project checkout")
	}
	project, err := filepath.EvalSymlinks(p.project)
	if err != nil || scope.Project != project {
		return op, nil, wire.Error(transport.ProtocolCodeForbidden, "git land project does not match this provider")
	}
	root, err := git(ctx, project, "rev-parse", "--show-toplevel")
	if err != nil || root != project {
		return op, nil, wire.Error(transport.ProtocolCodeForbidden, "git land requires the root of the provider checkout")
	}
	if _, err := git(ctx, project, "check-ref-format", scope.TargetRef); err != nil {
		return op, nil, wire.Error(transport.ProtocolCodeInvalid, "invalid target ref")
	}
	layout, err := p.inputs.ResolveForProject(ctx, project)
	if err != nil {
		return op, nil, refuse(wire.GitLandFailed, "landing runtime is unavailable")
	}
	common, err := executor.WorktreeCommonDirectory(ctx, project)
	if err != nil || executor.ValidateManagedWorktreeLocation(project, common, layout.Root) != nil {
		return op, nil, refuse(wire.GitLandFailed, "landing runtime must be outside the source repository")
	}
	_, finish, err := maintenance.StartHost(ctx, project, "git-land", p.inputs)
	if err != nil {
		return op, nil, wire.Error(transport.ProtocolCodeForbidden, "landing maintenance admission refused")
	}
	return operation{project: project, directory: filepath.Join(layout.Root, "git-land", digest(common, project))}, finish, nil
}

func hasGitRedirect(env []string) bool {
	for _, item := range env {
		key, _, _ := strings.Cut(item, "=")
		switch key {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_QUARANTINE_PATH", "GIT_CONFIG",
			"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE":
			return true
		}
	}
	return false
}

func (p *Provider) ReadTarget(ctx context.Context, req wire.GitLandReadTargetRequest) (out wire.GitLandReadTargetResponse, err error) {
	op, finish, err := p.open(ctx, req.Scope)
	if err != nil {
		return out, err
	}
	defer finishOperation(&err, finish)
	target, err := resolveEndpoint(ctx, op.project, req.Scope.Repository, true)
	if err != nil {
		return out, err
	}
	commit, err := target.ref(ctx, op.project, req.Scope.TargetRef)
	if err != nil {
		return out, refuse(wire.GitLandTargetUnavailable, "cannot read target ref")
	}
	tree, err := op.importTree(ctx, target, req.Scope.TargetRef, commit)
	if err != nil {
		return out, refuse(wire.GitLandTargetUnavailable, "cannot read the tree of the observed target commit")
	}
	out = wire.GitLandReadTargetResponse{Scope: req.Scope, CommitOID: commit, TreeOID: tree}
	if req.OperationID != "" {
		record, err := op.allocation(req.OperationID).read()
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, refuse(wire.GitLandFailed, "landing receipt is unreadable")
		}
		if err == nil && record.Prepare.Scope == req.Scope && record.Target == target.identity() {
			out.OperationReceipt = record.Receipt
		}
	}
	return out, nil
}

func (p *Provider) Prepare(ctx context.Context, req wire.GitLandPrepareRequest) (out wire.GitLandPrepareResponse, err error) {
	op, finish, err := p.open(ctx, req.Scope)
	if err != nil {
		return out, err
	}
	defer finishOperation(&err, finish)
	if _, err := git(ctx, op.project, "check-ref-format", req.Source.Ref); err != nil {
		return out, wire.Error(transport.ProtocolCodeInvalid, "invalid source ref")
	}
	a := op.allocation(req.OperationID)
	unlock, err := a.lock(ctx, true)
	if err != nil {
		return out, err
	}
	defer unlock()
	if prior, err := a.read(); !errors.Is(err, os.ErrNotExist) {
		if err == nil && !prior.Released && prior.Prepared != nil && prior.Prepare == req {
			return *prior.Prepared, nil
		}
		return out, refuse(wire.GitLandFailed, "operation ID already allocated or unreadable")
	}
	target, err := resolveEndpoint(ctx, op.project, req.Scope.Repository, true)
	if err != nil {
		return out, err
	}
	source, err := resolveEndpoint(ctx, op.project, req.Source.Repository, false)
	if err != nil {
		return out, err
	}
	record := allocationRecord{
		Version: 1, Prepare: req, Source: source.identity(), Target: target.identity(),
	}
	if err := a.save(record); err != nil {
		return out, refuse(wire.GitLandFailed, "cannot record the landing allocation")
	}
	defer func() {
		if err == nil {
			return
		}
		var refusal *transport.ProtocolError
		if errors.As(err, &refusal) {
			if reason, _ := wire.GitLandErrorReason(refusal); reason == wire.GitLandCleanupUnconfirmed {
				return
			}
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if releaseErr := a.release(cleanup, &record); releaseErr != nil {
			err = releaseErr
		}
	}()
	out, err = a.prepare(ctx, req, target, source)
	if err == nil {
		record.Prepared = &out
		if e := a.save(record); e != nil {
			err = refuse(wire.GitLandFailed, "cannot record the prepared candidate")
		}
	}
	return out, err
}

func (p *Provider) Apply(ctx context.Context, req wire.GitLandApplyRequest) (out wire.GitLandApplyResponse, err error) {
	op, finish, err := p.open(ctx, req.Scope)
	if err != nil {
		return out, err
	}
	defer func() {
		if e := finish(); e != nil && err == nil {
			err = refuse(wire.GitLandWriteUnconfirmed, "target receipt recorded but landing enrollment did not settle")
		}
	}()
	a := op.allocation(req.OperationID)
	unlock, err := a.lock(ctx, false)
	if err != nil {
		return out, err
	}
	defer unlock()
	record, err := a.read()
	if err != nil || !record.matches(req) {
		return out, refuse(wire.GitLandCandidateChanged, "apply does not name the recorded verified candidate")
	}
	if record.Receipt != nil {
		return *record.Receipt, nil
	}
	if record.WriteEntered {
		return out, refuse(wire.GitLandWriteUnconfirmed, "cannot repeat an unconfirmed target update")
	}
	if record.Released {
		return out, refuse(wire.GitLandCandidateChanged, "prepared worktree was released")
	}
	target, source, err := a.validateApply(ctx, req, record)
	if err != nil {
		return out, err
	}
	// Record entry before starting any ref write. A lost reply cannot grant
	// another write with the same operation identity.
	record.WriteEntered = true
	if err := a.save(record); err != nil {
		return out, refuse(wire.GitLandFailed, "cannot record target write intent")
	}
	if err := a.updateTarget(ctx, req, target, source); err != nil {
		if reason, known := wire.GitLandErrorReason(err); known && reason != wire.GitLandWriteUnconfirmed {
			record.WriteEntered = false
			if saveErr := a.save(record); saveErr != nil {
				return out, refuse(wire.GitLandWriteUnconfirmed, "cannot record the target write refusal")
			}
		}
		return out, err
	}
	out = wire.GitLandApplyResponse{
		Scope: req.Scope, OperationID: req.OperationID, OldTargetOID: req.ExpectedTargetOID,
		AppliedCommitOID: req.CandidateOID, ReceiptRef: a.handle,
	}
	record.Receipt = &out
	if err := a.save(record); err != nil {
		return out, refuse(wire.GitLandWriteUnconfirmed, "cannot record target write acknowledgment")
	}
	return out, nil
}

func (p *Provider) Release(ctx context.Context, req wire.GitLandReleaseRequest) (out wire.GitLandReleaseResponse, err error) {
	op, finish, err := p.open(ctx, req.Scope)
	if err != nil {
		return out, err
	}
	defer finishOperation(&err, finish)
	a := op.allocation(req.OperationID)
	out = wire.GitLandReleaseResponse{Scope: req.Scope, OperationID: req.OperationID, Disposition: "already_removed"}
	if req.WorkspaceHandle != "" && req.WorkspaceHandle != a.handle {
		return out, refuse(wire.GitLandCleanupUnconfirmed, "cleanup handle does not match this allocation")
	}
	unlock, err := a.lock(ctx, true)
	if err != nil {
		return out, err
	}
	defer unlock()
	record, err := a.read()
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil || record.Prepare.Scope != req.Scope {
		return out, refuse(wire.GitLandCleanupUnconfirmed, "cleanup could not establish allocation identity")
	}
	if record.Released {
		return out, nil
	}
	if err := a.release(ctx, &record); err != nil {
		return out, err
	}
	out.Disposition = "removed"
	return out, nil
}

func finishOperation(err *error, finish func() error) {
	if e := finish(); e != nil && *err == nil {
		*err = refuse(wire.GitLandFailed, "landing maintenance enrollment did not settle")
	}
}
