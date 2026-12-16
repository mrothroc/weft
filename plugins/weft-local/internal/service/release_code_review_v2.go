package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"wefthq.dev/weft/core/plugin/transport"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

// ReleaseReviewChain owns one serial run under the release producer lock.
type ReleaseReviewChain struct {
	store        storage.Store
	port         storage.ReleaseReviewStore
	owner        reviewer.Provider
	policy       reviewchain.Policy
	scope        reviewchain.ReleaseScope
	attempt      *model.ReleaseReviewAttempt
	prior        *model.ReviewResult
	priorOutcome reviewer.Outcome
	evaluation   *codegate.Evaluation
	sourceSHA    string
	Result       *model.ReviewResult
	Static       releasecode.EvidenceV2
	Pending      *reviewer.Request
}

func (s *ReleaseCodeReviewService) BeginChain(ctx context.Context, scope reviewchain.ReleaseScope, policy reviewchain.Policy) (*ReleaseReviewChain, func(), error) {
	active, err := codeAttestActiveProvider(ctx)
	if err != nil {
		return nil, nil, err
	}
	port, ok := s.store.(storage.ReleaseReviewStore)
	if !ok {
		return nil, nil, errors.New("release review attempt storage unavailable")
	}
	scope.PolicySHA256, err = policy.Digest()
	if err != nil {
		return nil, nil, err
	}
	unlock, err := port.AcquireReleaseProducerLock(ctx, scope.ReleaseID)
	if err != nil {
		return nil, nil, err
	}
	c := &ReleaseReviewChain{store: s.store, port: port, scope: scope, policy: policy, owner: reviewer.Provider{PluginID: active.PluginID, DiscoverySource: active.DiscoverySource, Component: active.Component}}
	if err := c.beginStatic(ctx); err != nil {
		unlock()
		return nil, nil, err
	}
	return c, unlock, nil
}

// Snapshot only the latest replay candidate before admission supersedes it.
// Its digest must still match the fully resolved request before reuse.
func (c *ReleaseReviewChain) beginStatic(ctx context.Context) error {
	identity, err := c.identity(ctx, c.policy.Reviewers[0])
	if err != nil {
		return err
	}
	last, err := c.port.LatestReleaseReviewAttempt(ctx, c.scope.ReleaseID, identity.ID)
	if err != nil {
		return err
	}
	if last != nil && last.State == model.ReleaseReviewAttemptFinalized {
		req, err := codeAttestDecodeRequest(last.RequestJSON, last.InputDigest)
		if err == nil {
			out, ok, err := (reviewchain.StorageReplay{Store: c.port}).Lookup(req)
			if err != nil {
				return err
			}
			if ok {
				c.prior, err = c.store.GetReviewResult(ctx, last.ResultID)
				if err != nil {
					return err
				}
				c.priorOutcome = out
			}
		}
	}
	return c.store.WithTx(ctx, func(tx storage.Store) error {
		if err := validateCodeScope(ctx, tx, c.scope.ProjectID, c.scope.ReleaseID); err != nil {
			return err
		}
		port, ok := tx.(storage.ReleaseReviewStore)
		if !ok {
			return errors.New("transactional release review storage unavailable")
		}
		c.attempt, err = c.admit(ctx, port, identity)
		return err
	})
}

func (c *ReleaseReviewChain) admit(ctx context.Context, port storage.ReleaseReviewStore, id reviewer.Reviewer) (*model.ReleaseReviewAttempt, error) {
	return port.AdmitReleaseReviewAttempt(ctx, model.AdmitReleaseReviewAttempt{
		ProjectID: c.scope.ProjectID, ReleaseID: c.scope.ReleaseID, Slot: id.ID, OwnerPluginID: c.owner.PluginID, OwnerSource: c.owner.DiscoverySource, OwnerComponent: c.owner.Component,
		AdapterVersion: id.AdapterVersion, ConfigSHA256: id.ConfigSHA256, PolicySHA256: c.scope.PolicySHA256})
}

func (c *ReleaseReviewChain) identity(ctx context.Context, spec reviewchain.ReviewerSpec) (reviewer.Reviewer, error) {
	id := reviewer.Reviewer{ID: spec.ID, Owner: c.owner, Provider: c.owner, AdapterVersion: "1", ReviewerID: spec.ReviewerID, Model: spec.Model}
	switch spec.Kind {
	case reviewchain.KindStatic:
		id.TrustKind = "deterministic"
	case reviewchain.KindAttest:
		id.TrustKind = "human"
	case reviewchain.KindCommand:
		id.TrustKind = "external"
		id.Provider = reviewer.Provider(spec.Provider)
		snapshot, err := transport.RuntimeContextFromContext(ctx)
		if err != nil {
			return id, err
		}
		if !slices.ContainsFunc(snapshot.Capabilities["review:reviewer-v1"], func(p transport.CapabilityProvider) bool {
			return p.PluginID == id.Provider.PluginID && p.DiscoverySource == id.Provider.DiscoverySource && p.Component == id.Provider.Component
		}) {
			return id, fmt.Errorf("reviewer %s is not an active review:reviewer-v1 provider", spec.ID)
		}
	}
	digest, err := reviewchain.AdapterDigest(spec)
	id.ConfigSHA256 = digest
	return id, err
}

func reviewTasks(ctx context.Context, store storage.Store, release string) ([]string, error) {
	tasks, err := store.ListTasks(ctx, storage.TaskFilter{ReleaseID: release})
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, task := range tasks {
		if task.Status != model.TaskStatusCancelled {
			ids = append(ids, task.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

func (c *ReleaseReviewChain) Run(ctx context.Context, base string, roster []reviewer.File, files []codegate.CodeFile, sourceSHA string) (reviewchain.RunResult, error) {
	c.scope.BaseRef, c.scope.Files, c.sourceSHA = base, roster, sourceSHA
	ids, err := reviewTasks(ctx, c.store, c.scope.ReleaseID)
	if err != nil {
		return reviewchain.RunResult{}, err
	}
	c.scope.TaskIDs = ids
	policy := c.policy
	policy.Reviewers = slices.DeleteFunc(slices.Clone(policy.Reviewers), func(s reviewchain.ReviewerSpec) bool {
		return s.Kind == reviewchain.KindAttest && !slices.Contains(policy.Required, s.ID)
	})
	runner := reviewchain.Runner{
		Bind:    func(spec reviewchain.ReviewerSpec) (reviewer.Reviewer, error) { return c.identity(ctx, spec) },
		Ports:   map[string]reviewchain.Port{reviewchain.KindStatic: reviewchain.StaticAdapter{Capture: func(e *codegate.Evaluation) { c.evaluation = e }}, reviewchain.KindCommand: reviewchain.CommandPort{}},
		Replay:  chainReplay{ctx, c},
		Publish: func(q reviewer.Request, out reviewer.Outcome) error { return c.publish(ctx, q, out) },
	}
	return runner.Run(ctx, policy, c.scope, files)
}

// A replay miss must bind a fresh attempt before the runner launches a port
// or returns a pending attestation.
type chainReplay struct {
	ctx   context.Context
	chain *ReleaseReviewChain
}

func (r chainReplay) Lookup(q reviewer.Request) (reviewer.Outcome, bool, error) {
	c := r.chain
	if q.Reviewer.TrustKind == "deterministic" {
		if err := c.prepare(r.ctx, q); err != nil || c.prior == nil || c.priorOutcome.Verdict.InputID != q.InputID {
			return reviewer.Outcome{}, false, err
		}
		return c.priorOutcome, true, c.publish(r.ctx, q, c.priorOutcome)
	}
	out, ok, err := (reviewchain.StorageReplay{Store: c.port}).Lookup(q)
	if err == nil && !ok {
		return out, false, c.prepare(r.ctx, q)
	}
	if ok && err == nil {
		c.Result, err = c.port.FindCompletedReleaseReviewResult(r.ctx, q.ReleaseID, q.Reviewer.ID, q.InputID)
	}
	return out, ok, err
}

func (c *ReleaseReviewChain) prepare(ctx context.Context, q reviewer.Request) error {
	if q.Reviewer.TrustKind != "deterministic" {
		a, err := c.port.LatestReleaseReviewAttempt(ctx, q.ReleaseID, q.Reviewer.ID)
		if err != nil {
			return err
		}
		if q.Reviewer.TrustKind == "human" && a != nil && a.State == model.ReleaseReviewAttemptBound && a.InputDigest == q.InputID {
			c.Pending = &q
			return nil
		}
		c.attempt, err = c.admit(ctx, c.port, q.Reviewer)
		if err != nil {
			return err
		}
	}
	if q.Reviewer.TrustKind == "human" {
		pending := q
		c.Pending = &pending
	}
	digest := q.InputID
	q.InputID = ""
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	c.attempt, err = c.port.BindReleaseReviewAttemptScope(ctx, c.attempt.AttemptID, raw, digest)
	return err
}

func (c *ReleaseReviewChain) publish(ctx context.Context, q reviewer.Request, out reviewer.Outcome) error {
	id := q.Reviewer
	e := releasecode.EvidenceV2{Version: releasecode.Version, AttemptID: c.attempt.AttemptID, Slot: id.ID, ProjectID: q.ProjectID, ReleaseID: q.ReleaseID, RequestSHA256: q.InputID, PolicySHA256: q.PolicySHA256, Owner: releasecode.Tuple(id.Owner), Provider: releasecode.Tuple(id.Provider), Adapter: releasecode.Adapter{Version: id.AdapterVersion, ConfigSHA256: id.ConfigSHA256}}
	if v := out.Verdict; v != nil {
		e.Complete = true
		e.Disposition = strings.ToLower(v.Disposition)
		e.ReviewerID, e.ReviewerKind, e.Model, e.TrustKind, e.Summary = v.ReviewerID, v.ReviewerKind, v.Model, v.TrustKind, v.Summary
		for _, f := range v.Findings {
			e.Findings = append(e.Findings, releasecode.EvidenceFinding(f))
		}
		if id.TrustKind == "deterministic" {
			if c.evaluation != nil {
				e.Checks = c.evaluation.CheckResults
				e.Coverage.Structural = true
				for i, n := range c.evaluation.Applicable {
					e.Coverage.Applicable += n
					e.Coverage.Completed += c.evaluation.Completed[i]
				}
			} else {
				prior, err := releasecode.DecodeReviewEvidence(c.prior.EvidenceJSON)
				if err != nil {
					return err
				}
				e.Coverage, e.Checks, e.ReusedFrom = prior.Coverage, prior.Checks, c.prior.ID
			}
		}
	} else {
		e.Disposition, e.Reason = releasecode.DispositionUnable, out.Reason
	}
	e.Normalize()
	if err := e.Validate(q.ProjectID, q.ReleaseID, e.Disposition); err != nil {
		return err
	}
	if id.TrustKind == "deterministic" {
		c.Static = e
	}
	evidence, err := json.Marshal(e)
	if err != nil {
		return err
	}
	findings, err := json.Marshal(e.Findings)
	if err != nil {
		return err
	}
	return c.store.WithTx(ctx, func(tx storage.Store) error {
		port, ok := tx.(storage.ReleaseReviewStore)
		if !ok {
			return errors.New("transactional release review storage unavailable")
		}
		if err := validateCodeScope(ctx, tx, q.ProjectID, q.ReleaseID); err != nil {
			return err
		}
		current, err := port.LatestReleaseReviewAttempt(ctx, q.ReleaseID, id.ID)
		if err != nil {
			return err
		}
		if current == nil || current.AttemptID != e.AttemptID {
			return errors.New("review attempt superseded")
		}
		tasks, err := reviewTasks(ctx, tx, q.ReleaseID)
		if err != nil {
			return err
		}
		if !slices.Equal(tasks, q.Roster.TaskIDs) {
			return errors.New("release task roster changed")
		}
		release, err := tx.GetRelease(ctx, q.ReleaseID)
		if err != nil {
			return err
		}
		target, err := gates.ResolveTargetRepo(release.Labels, q.Root)
		if err != nil {
			return err
		}
		if target.Status != gates.ResolutionResolved || len(target.Roots) != 1 || target.Roots[0] != q.Root {
			return errors.New("release target changed")
		}
		if err := releasecode.Clean(ctx, q.Root); err != nil {
			return err
		}
		head, err := releasecode.Head(ctx, q.Root)
		if err != nil {
			return err
		}
		if head != q.HeadCommit {
			return errors.New("review HEAD changed")
		}
		c.Result, err = port.FinalizeReleaseReviewAttempt(ctx, model.FinalizeReleaseReviewAttempt{AttemptID: e.AttemptID, Verdict: e.Disposition, FindingsJSON: string(findings), EvidenceJSON: string(evidence), SourceSHA: c.sourceSHA, ReusedFrom: e.ReusedFrom})
		if err != nil {
			return err
		}
		if id.TrustKind == "deterministic" && e.Complete {
			_, err = tx.UpdateRelease(ctx, q.ReleaseID, model.UpdateRelease{SourceSHA: &c.sourceSHA})
		}
		return err
	})
}
