package landqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
)

type GitClient struct {
	Router        *plugin.ComponentRouter
	CleanupRouter *plugin.ComponentRouter
}

func invoke[T any](ctx context.Context, router *plugin.ComponentRouter, component, method string,
	request any, decode func(json.RawMessage) (T, error)) (T, error) {
	var zero T
	raw, err := json.Marshal(request)
	if err != nil {
		return zero, err
	}
	response, err := router.RouteComponent(ctx, component, &transport.Request{
		Type: transport.TypeRequest, Component: component, Method: method, Params: raw, RequestID: uuid.NewString(),
	})
	if err != nil {
		return zero, err
	}
	if response == nil {
		return zero, errors.New("provider returned no response")
	}
	if response.Error != nil {
		return zero, response.Error
	}
	return decode(response.Result)
}

func callGit[Q, R any](ctx context.Context, router *plugin.ComponentRouter, method string, req Q,
	check func(json.RawMessage) (Q, error), decode func(json.RawMessage, Q) (R, error)) (R, error) {
	var zero R
	raw, err := json.Marshal(req)
	if err != nil {
		return zero, err
	}
	if _, err = check(raw); err != nil {
		return zero, err
	}
	call, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	return invoke(call, router, wire.ComponentGitHost, method, req, func(raw json.RawMessage) (R, error) { return decode(raw, req) })
}

func (g GitClient) ReadTarget(ctx context.Context, r wire.GitLandReadTargetRequest) (wire.GitLandReadTargetResponse, error) {
	return callGit(ctx, g.Router, wire.MethodGitLandReadTarget, r, wire.DecodeGitLandReadTargetRequest, wire.DecodeGitLandReadTargetResponse)
}
func (g GitClient) Prepare(ctx context.Context, r wire.GitLandPrepareRequest) (wire.GitLandPrepareResponse, error) {
	return callGit(ctx, g.Router, wire.MethodGitLandPrepare, r, wire.DecodeGitLandPrepareRequest, wire.DecodeGitLandPrepareResponse)
}
func (g GitClient) Apply(ctx context.Context, r wire.GitLandApplyRequest) (wire.GitLandApplyResponse, error) {
	return callGit(ctx, g.Router, wire.MethodGitLandApply, r, wire.DecodeGitLandApplyRequest, wire.DecodeGitLandApplyResponse)
}
func (g GitClient) Release(ctx context.Context, r wire.GitLandReleaseRequest) (wire.GitLandReleaseResponse, error) {
	return callGit(ctx, g.CleanupRouter, wire.MethodGitLandRelease, r, wire.DecodeGitLandReleaseRequest, wire.DecodeGitLandReleaseResponse)
}

type VerificationClient struct {
	StatusRouter *plugin.ComponentRouter
	Router       *plugin.ComponentRouter
	Workflow     string
	Fallback     string
	Gates        []string
}

func (v VerificationClient) request(p wire.GitLandPrepareResponse) wire.LandVerificationRequest {
	return wire.LandVerificationRequest{Prepared: p, Workflow: v.Workflow, Fallback: v.Fallback, Gates: v.Gates}
}

func (v VerificationClient) Verify(ctx context.Context, p wire.GitLandPrepareResponse) (Verification, *Failure) {
	req := v.request(p)
	planCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	plan, err := invoke(planCtx, v.Router, "gates", wire.MethodLandVerificationPlan, req, func(raw json.RawMessage) (wire.LandVerificationPlan, error) {
		return wire.DecodeLandVerificationPlan(raw, req)
	})
	if err != nil {
		return Verification{Drained: true}, verifyFailure(ctx, err)
	}
	evidence, err := json.Marshal(wire.LandVerificationEvidence{Landing: req, Digest: plan.Digest})
	if err != nil {
		return Verification{Drained: true}, verifyFailure(ctx, err)
	}
	evalCtx, stop := context.WithTimeout(ctx, 9*time.Minute)
	defer stop()
	verdict, err := plugin.EvaluateGateComponent(evalCtx, v.Router, "gates", plan.Gate, evidence)
	drainCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), DrainWait)
	defer finish()
	result := Verification{Drained: v.Drained(drainCtx, p), Digest: plan.Digest}
	if err != nil {
		return result, verifyFailure(ctx, err)
	}
	switch {
	case verdict.Result.NotApplicable || verdict.Result.EvaluationSkipped:
		return result, verifyFailure(ctx, errors.New("required gate produced no evaluated verdict"))
	case !verdict.Result.Passed:
		return result, fail(Refused, VerificationRed, verdict.Result.Reason, "inspect the verification failure on the rebased candidate")
	default:
		result.Passed = true
		return result, nil
	}
}

func (v VerificationClient) Drained(ctx context.Context, p wire.GitLandPrepareResponse) bool {
	req := v.request(p)
	status, err := invoke(ctx, v.StatusRouter, "gates", wire.MethodLandVerificationStatus, req, func(raw json.RawMessage) (wire.LandVerificationStatus, error) {
		return wire.DecodeLandVerificationStatus(raw, req)
	})
	return err == nil && *status.Drained
}

// SettlementClient routes a confirmed landing to the policy owner's normal
// task-completion path. The owner resolves the named task from its own schema;
// the host only forwards the opaque owner input and the land evidence.
type SettlementClient struct {
	Router *plugin.ComponentRouter
}

func (s SettlementClient) Settle(ctx context.Context, item Item, admission Admission, e Entry) (Settlement, *Failure) {
	if e.Prepare == nil || e.Receipt == nil {
		return Settlement{}, fail(Stopped, ProviderUnavailable, "settlement requires confirmed land evidence", "resume the journal")
	}
	req := wire.LandSettlementRequest{
		Scope:            e.Prepare.Scope,
		ItemKey:          item.Key,
		OperationID:      e.Operation,
		Source:           admission.Source,
		AppliedCommitOID: e.Receipt.AppliedCommitOID,
		VerifiedTreeOID:  e.Prepare.CandidateTreeOID,
		OwnerInput:       admission.OwnerInput,
	}
	if e.Verification != nil {
		req.PolicyDigest = e.Verification.Digest
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	response, err := invoke(call, s.Router, "gates", wire.MethodLandSettle, req, func(raw json.RawMessage) (wire.LandSettlementResponse, error) {
		return wire.DecodeLandSettlementResponse(raw, req)
	})
	if err != nil {
		return Settlement{}, settleFailure(ctx, err)
	}
	return Settlement{Disposition: response.Disposition, Reason: Reason(response.Reason), Reference: response.AuditRef, Task: response.Task}, nil
}

func settleFailure(ctx context.Context, err error) *Failure {
	if ctx.Err() != nil {
		return fail(Stopped, Interrupted, "", "resume the journal when ready")
	}
	f := fail(Stopped, ProviderUnavailable, "", "inspect the settlement provider and resume the journal")
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		f.Detail, f.ProviderCode, f.ProviderReason = pe.Message, pe.Code, pe.ErrorKind()
	}
	return f
}

func verifyFailure(ctx context.Context, err error) *Failure {
	if ctx.Err() != nil {
		return fail(Stopped, Interrupted, "", "resume the journal when ready")
	}
	f := fail(Stopped, VerificationUnavailable, "", "inspect the verification provider and policy")
	var pe *transport.ProtocolError
	if errors.As(err, &pe) {
		f.Detail, f.ProviderCode, f.ProviderReason = pe.Message, pe.Code, pe.ErrorKind()
		if pe.ErrorKind() == string(wire.GitLandCandidateChanged) {
			f.Outcome, f.Reason = Refused, Reason(wire.GitLandCandidateChanged)
		}
	} else if plugin.IsDaemonRestartRequired(err) {
		f.Detail = fmt.Sprint(err)
		f.NextStep = "restart and resume with the recorded providers"
	}
	return f
}
