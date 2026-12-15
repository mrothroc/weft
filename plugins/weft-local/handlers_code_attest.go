package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// codeAttestParams is the `code attest` request shape. It is intentionally not
// wired into registerHandler or any schema in this prep PR; the registration
// and the shipped schema land separately.
type codeAttestParams struct {
	Action       string          `json:"action"`
	ProjectID    string          `json:"project_id"`
	ReleaseID    string          `json:"release_id"`
	InputID      string          `json:"input_id"`
	ReviewerID   string          `json:"reviewer_id"`
	ReviewerKind string          `json:"reviewer_kind"`
	Model        string          `json:"model"`
	Disposition  string          `json:"disposition"`
	Findings     json.RawMessage `json:"findings,omitempty"`
	Summary      string          `json:"summary"`
}

// codeAttest records an independent human or agent verdict against a pending
// attestation attempt. It is intentionally unreachable in this PR: the action
// is not registered and appears in no schema. The provider tuple, file list and
// trust label are never accepted from the request.
func (p *Plugin) codeAttest(ctx context.Context, req codeAttestParams) (HandlerResult, error) {
	findings := []pluginreview.Finding{}
	if strings.TrimSpace(string(req.Findings)) != "" {
		decoded, err := decodeAttestationFindings(req.Findings)
		if err != nil {
			return HandlerResult{}, err
		}
		findings = decoded
	}
	release, err := p.store.GetRelease(ctx, req.ReleaseID)
	if err != nil {
		return HandlerResult{}, err
	}
	if release == nil {
		return HandlerResult{}, errors.New("release reader returned nil without an error")
	}
	root := p.projectRootResolved
	if root == "" || p.projectRootResolveErr != nil {
		return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: "code attest is unavailable: no resolved project root"}
	}
	target, err := gates.ResolveTargetRepo(release.Labels, root)
	if err != nil {
		return HandlerResult{}, err
	}
	if target.Status != gates.ResolutionResolved || len(target.Roots) != 1 || target.Roots[0] != root {
		return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: gates.ReleaseCodeReviewTargetRefusal(req.ReleaseID, target)}
	}
	head, err := releasecode.Head(ctx, root)
	if err != nil {
		return HandlerResult{}, err
	}
	policy, err := reviewchain.LoadPolicy(ctx, root, head)
	if err != nil {
		return HandlerResult{}, err
	}
	out, err := service.NewReleaseCodeAttestService(p.store).Attest(ctx, service.CodeAttestCommand{
		ProjectID: req.ProjectID, ReleaseID: req.ReleaseID, InputID: req.InputID,
		ReviewerID: req.ReviewerID, ReviewerKind: req.ReviewerKind, Model: req.Model,
		Disposition: req.Disposition, Findings: findings, Summary: req.Summary,
		Policy: policy,
	})
	if err != nil {
		var refusal *service.CodeAttestationRefusal
		if errors.As(err, &refusal) {
			code := "CONFLICT"
			switch {
			case errors.Is(err, model.ErrForbidden):
				code = "FORBIDDEN"
			case errors.Is(err, model.ErrInvalid):
				code = "INVALID_PARAMS"
			case errors.Is(err, model.ErrNotFound):
				code = "NOT_FOUND"
			}
			return HandlerResult{}, &ProtocolError{Code: code, Message: refusal.Error(), Details: map[string]any{"rule": refusal.Rule}}
		}
		return HandlerResult{}, err
	}
	return result(out), nil
}
