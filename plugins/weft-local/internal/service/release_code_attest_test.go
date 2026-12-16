package service_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

const (
	attestSlotID = "attest"
	staticSlotID = "static"
	// attestInputID is the fallback input id used before an attest attempt is
	// bound; a bound attempt supplies its own canonical request digest.
	attestInputID  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	attestConfigSH = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

type attestFixture struct {
	ctx          context.Context
	store        storage.Store
	native       *sqlite.SQLiteStore
	port         storage.ReleaseReviewStore
	svc          *service.ReleaseCodeAttestService
	project      *model.Project
	release      *model.Release
	policy       reviewchain.Policy
	scope        reviewchain.ReleaseScope
	identities   map[string]reviewer.Reviewer
	policySHA    string
	attestDigest string
	staticDigest string
}

func newAttestFixture(t *testing.T) *attestFixture {
	t.Helper()
	root := t.TempDir()
	store, err := storeinit.OpenSQLite(filepath.Join(root, "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	native, ok := store.(*sqlite.SQLiteStore)
	if !ok {
		t.Fatal("sqlite store has an unexpected concrete type")
	}
	port, ok := store.(storage.ReleaseReviewStore)
	if !ok {
		t.Fatal("sqlite store does not implement the release review port")
	}
	ctx := attestRuntimeContext(t, t.Context())
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "attest fixture"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release"})
	if err != nil {
		t.Fatal(err)
	}
	owner := reviewer.Provider{PluginID: "weft-local", DiscoverySource: "bundled", Component: "code_review"}
	policy := reviewchain.Policy{
		Version:   reviewchain.PolicyVersion,
		Reviewers: []reviewchain.ReviewerSpec{{ID: staticSlotID, Kind: reviewchain.KindStatic}, {ID: attestSlotID, Kind: reviewchain.KindAttest}},
		Required:  []string{attestSlotID, staticSlotID},
	}
	policySHA, err := policy.Digest()
	if err != nil {
		t.Fatalf("digest fixture policy: %v", err)
	}
	scope := reviewchain.ReleaseScope{
		ProjectID:    project.ID,
		ReleaseID:    release.ID,
		BaseRef:      strings.Repeat("a", 40),
		HeadCommit:   strings.Repeat("b", 40),
		Root:         "/project",
		TaskIDs:      []string{"t1"},
		Files:        []reviewer.File{{Path: "a.go", Status: "M", Bytes: 0, SHA256: strings.Repeat("e", 64)}},
		Guidance:     "Check bounds",
		Focus:        "all",
		PolicySHA256: policySHA,
	}
	identities := map[string]reviewer.Reviewer{
		staticSlotID: {
			ID: staticSlotID, TrustKind: "deterministic", Owner: owner, Provider: owner,
			AdapterVersion: "1", ConfigSHA256: attestConfigSH,
		},
		attestSlotID: {
			ID: attestSlotID, TrustKind: "external", Owner: owner, Provider: owner,
			AdapterVersion: "1", ConfigSHA256: attestConfigSH,
			ReviewerID: "second-model-reader", Model: "second-model",
		},
	}
	return &attestFixture{ctx: ctx, store: store, native: native, port: port, svc: service.NewReleaseCodeAttestService(store), project: project, release: release, policy: policy, scope: scope, identities: identities, policySHA: policySHA}
}

func attestRuntimeContext(t *testing.T, parent context.Context) context.Context {
	t.Helper()
	identity := transport.PluginIdentity{PluginID: "weft-local", DiscoverySource: "bundled"}
	snapshot := transport.RuntimeContext{
		Version:         transport.RuntimeContextVersion,
		Recipient:       identity,
		ComponentOwners: map[string]transport.PluginIdentity{"code_review": identity},
		Capabilities: map[string][]transport.CapabilityProvider{
			"review:code": {{PluginIdentity: identity, Component: "code_review"}},
		},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := transport.WithRequestRuntimeContext(parent, raw)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// request builds the slot's V1 reviewer request from the shared release scope.
// The mutate hook changes exactly one field so a test can bind a prior slot to
// a deliberately different scope.
func (f *attestFixture) request(t *testing.T, slot string, mutate func(*reviewer.Request)) reviewer.Request {
	t.Helper()
	req, err := reviewchain.BuildRequest(f.scope, f.identities[slot])
	if err != nil {
		t.Fatalf("build %s request: %v", slot, err)
	}
	if mutate != nil {
		mutate(&req)
	}
	req.InputID = ""
	return req
}

// attestCanonical marshals the reviewer package's digest-canonical request
// bytes: compact JSON in declaration order with input_id omitted, the exact
// bytes Digest hashes. It returns those bytes and the digest.
func attestCanonical(t *testing.T, req reviewer.Request) ([]byte, string) {
	t.Helper()
	req.InputID = ""
	digest, err := req.Digest()
	if err != nil {
		t.Fatalf("digest canonical request: %v", err)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal canonical request: %v", err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != digest {
		t.Fatal("canonical request bytes do not hash to the request digest")
	}
	return raw, digest
}

func (f *attestFixture) admitOnly(t *testing.T, slot string) *model.ReleaseReviewAttempt {
	t.Helper()
	attempt, err := f.port.AdmitReleaseReviewAttempt(f.ctx, model.AdmitReleaseReviewAttempt{
		ProjectID: f.project.ID, ReleaseID: f.release.ID, Slot: slot,
		OwnerPluginID: "weft-local", OwnerSource: "bundled", OwnerComponent: "code_review",
		AdapterVersion: "1", ConfigSHA256: attestConfigSH, PolicySHA256: f.policySHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	return attempt
}

func (f *attestFixture) admitBound(t *testing.T, slot string, mutate func(*reviewer.Request)) *model.ReleaseReviewAttempt {
	t.Helper()
	attempt := f.admitOnly(t, slot)
	req := f.request(t, slot, mutate)
	raw, digest := attestCanonical(t, req)
	bound, err := f.port.BindReleaseReviewAttemptScope(f.ctx, attempt.AttemptID, raw, digest)
	if err != nil {
		t.Fatal(err)
	}
	switch slot {
	case attestSlotID:
		f.attestDigest = digest
	case staticSlotID:
		f.staticDigest = digest
	}
	return bound
}

func (f *attestFixture) admitBoundWithOwner(t *testing.T, slot, pluginID, source, component string) *model.ReleaseReviewAttempt {
	t.Helper()
	attempt, err := f.port.AdmitReleaseReviewAttempt(f.ctx, model.AdmitReleaseReviewAttempt{
		ProjectID: f.project.ID, ReleaseID: f.release.ID, Slot: slot,
		OwnerPluginID: pluginID, OwnerSource: source, OwnerComponent: component,
		AdapterVersion: "1", ConfigSHA256: attestConfigSH, PolicySHA256: f.policySHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := f.request(t, slot, nil)
	raw, digest := attestCanonical(t, req)
	bound, err := f.port.BindReleaseReviewAttemptScope(f.ctx, attempt.AttemptID, raw, digest)
	if err != nil {
		t.Fatal(err)
	}
	f.attestDigest = digest
	return bound
}

// useImplementerModels installs an implementer-model set on the fixture policy
// and re-binds the shared digest so the attempt and the submission agree.
func (f *attestFixture) useImplementerModels(t *testing.T, models []string) {
	t.Helper()
	f.policy.ImplementerModels = models
	digest, err := f.policy.Digest()
	if err != nil {
		t.Fatal(err)
	}
	f.policySHA = digest
	f.scope.PolicySHA256 = digest
}

// completePriorStatic records a completed structural static reviewer row so the
// attest slot's prior-step requirement is satisfied.
func (f *attestFixture) completePriorStatic(t *testing.T) {
	t.Helper()
	f.completePriorStaticWith(t, nil)
}

// completePriorStaticWith finalizes the static slot against a request that the
// mutate hook may deliberately alter from the shared scope.
func (f *attestFixture) completePriorStaticWith(t *testing.T, mutate func(*reviewer.Request)) {
	t.Helper()
	attempt := f.admitBound(t, staticSlotID, mutate)
	evidence := releasecode.EvidenceV2{
		Version: releasecode.Version2, AttemptID: attempt.AttemptID, Slot: staticSlotID,
		ProjectID: f.project.ID, ReleaseID: f.release.ID,
		RequestSHA256: f.staticDigest, PolicySHA256: f.policySHA,
		Owner:      releasecode.Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "code_review"},
		Provider:   releasecode.Tuple{PluginID: "weft-local", DiscoverySource: "bundled", Component: "code_review"},
		Adapter:    releasecode.Adapter{Version: "1", ConfigSHA256: attestConfigSH},
		ReviewerID: "static", TrustKind: "deterministic", Summary: "static checks passed",
		Disposition: releasecode.DispositionStructural, Complete: true,
		Coverage: releasecode.Coverage{Structural: true, Applicable: 1, Completed: 1},
		Findings: []releasecode.EvidenceFinding{},
	}
	evidence.Normalize()
	if err := evidence.Validate(f.project.ID, f.release.ID, releasecode.DispositionStructural); err != nil {
		t.Fatalf("prior static evidence: %v", err)
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.port.FinalizeReleaseReviewAttempt(f.ctx, model.FinalizeReleaseReviewAttempt{
		AttemptID: attempt.AttemptID, Verdict: releasecode.DispositionStructural, FindingsJSON: "[]", EvidenceJSON: string(raw),
	}); err != nil {
		t.Fatalf("finalize prior static: %v", err)
	}
}

func (f *attestFixture) attest(t *testing.T, cmd service.CodeAttestCommand) (*service.CodeAttestationResult, error) {
	t.Helper()
	if cmd.ProjectID == "" {
		cmd.ProjectID = f.project.ID
	}
	if cmd.ReleaseID == "" {
		cmd.ReleaseID = f.release.ID
	}
	if cmd.InputID == "" {
		cmd.InputID = f.attestDigest
		if cmd.InputID == "" {
			cmd.InputID = attestInputID
		}
	}
	if cmd.ReviewerID == "" {
		cmd.ReviewerID = "independent-reader"
	}
	if cmd.ReviewerKind == "" {
		cmd.ReviewerKind = "human"
	}
	if cmd.Disposition == "" {
		cmd.Disposition = "APPROVED"
	}
	if cmd.Summary == "" {
		cmd.Summary = "checked both overflow branches"
	}
	if cmd.Policy.Version == 0 {
		cmd.Policy = f.policy
	}
	return f.svc.Attest(f.ctx, cmd)
}

func requireAttestRule(t *testing.T, err error, rule string) {
	t.Helper()
	var refusal *service.CodeAttestationRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("expected a typed attestation refusal, got %v", err)
	}
	if refusal.Rule != rule {
		t.Fatalf("refusal rule = %q, want %q (%v)", refusal.Rule, rule, err)
	}
}

func TestCodeAttestRecordsV2Row(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	result, err := f.attest(t, service.CodeAttestCommand{
		ReviewerID: "independent-reader", ReviewerKind: "agent", Model: "second-model",
		Disposition: "APPROVED", SubmittedBy: "orchestrator", Summary: "checked both overflow branches",
		Findings: []pluginreview.Finding{{Severity: "INFO", File: "sum.go", Message: "looks right"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Idempotent {
		t.Fatal("fresh submission reported idempotent")
	}
	if result.Result.Verdict != releasecode.DispositionApproved {
		t.Fatalf("verdict = %q, want %q", result.Result.Verdict, releasecode.DispositionApproved)
	}
	evidence, err := releasecode.DecodeReviewEvidence(result.Result.EvidenceJSON)
	if err != nil {
		t.Fatal(err)
	}
	if evidence.Version != releasecode.Version2 || evidence.Slot != attestSlotID {
		t.Fatalf("evidence identity = %+v", evidence)
	}
	if evidence.RequestSHA256 != f.attestDigest || evidence.PolicySHA256 != f.policySHA {
		t.Fatalf("evidence digests = %+v", evidence)
	}
	if evidence.TrustKind != "human" || evidence.ReviewerKind != "agent" {
		t.Fatalf("evidence trust = %q kind = %q, want human/agent", evidence.TrustKind, evidence.ReviewerKind)
	}
	if evidence.ReviewerID != "independent-reader" || evidence.SubmittedBy != "orchestrator" || evidence.Model != "second-model" {
		t.Fatalf("evidence reviewer/actor = %+v", evidence)
	}
	if evidence.Owner.PluginID != "weft-local" || evidence.Owner.DiscoverySource != "bundled" || evidence.Owner.Component != "code_review" {
		t.Fatalf("evidence owner = %+v", evidence.Owner)
	}
	if len(evidence.Findings) != 1 || evidence.Findings[0].Category != releasecode.UncategorizedCategory {
		t.Fatalf("findings category normalization = %+v", evidence.Findings)
	}
	latest, err := f.port.LatestReleaseReviewAttempt(f.ctx, f.release.ID, attestSlotID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.State != model.ReleaseReviewAttemptFinalized || latest.ResultID != result.Result.ID {
		t.Fatalf("attempt not finalized: %+v", latest)
	}
}

func TestCodeAttestRefusesNoPendingAttestation(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "no_pending_attestation")
}

func TestCodeAttestRefusesInputIDMismatch(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{InputID: strings.Repeat("e", 64)})
	requireAttestRule(t, err, "input_id_mismatch")
}

func TestCodeAttestRefusesInputIDNotMatchingStoredRequest(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	// Replace the stored request bytes while leaving the committed digest
	// column intact, so only the byte-level hash can catch the substitution.
	tampered := f.request(t, attestSlotID, func(r *reviewer.Request) { r.Guidance = "tampered guidance" })
	raw, _ := attestCanonical(t, tampered)
	if _, err := f.native.DB().ExecContext(f.ctx, `UPDATE release_review_attempts SET request_json = ? WHERE slot = ?`, string(raw), attestSlotID); err != nil {
		t.Fatal(err)
	}
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "stored_request_digest_mismatch")
}

func TestCodeAttestRefusesAlreadyFinalized(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	if _, err := f.attest(t, service.CodeAttestCommand{Summary: "first verdict"}); err != nil {
		t.Fatal(err)
	}
	_, err := f.attest(t, service.CodeAttestCommand{Summary: "a different verdict"})
	requireAttestRule(t, err, "already_finalized")
}

func TestCodeAttestRefusesConflictingResubmission(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	if _, err := f.attest(t, service.CodeAttestCommand{}); err != nil {
		t.Fatal(err)
	}
	_, err := f.attest(t, service.CodeAttestCommand{Disposition: "REJECTED", Summary: "changed my mind"})
	requireAttestRule(t, err, "already_finalized")
}

func TestCodeAttestIdenticalResubmissionReadsExistingRow(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	first, err := f.attest(t, service.CodeAttestCommand{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.attest(t, service.CodeAttestCommand{})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Idempotent {
		t.Fatal("identical resubmission was not reported idempotent")
	}
	if second.Result.ID != first.Result.ID {
		t.Fatalf("identical resubmission wrote a second row: %s vs %s", second.Result.ID, first.Result.ID)
	}
	latest, err := f.port.LatestReleaseReviewAttempt(f.ctx, f.release.ID, attestSlotID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.ResultID != first.Result.ID {
		t.Fatalf("attempt relinked to %s, want %s", latest.ResultID, first.Result.ID)
	}
}

func TestCodeAttestRefusesInactiveOwner(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBoundWithOwner(t, attestSlotID, "other-reviewer", "user", "code_review")
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "owner_not_active")
}

func TestCodeAttestRefusesClaimantOfAnyReleaseTask(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	claimants := []string{"author-one", "author-two", "independent-reader"}
	taskIDs := make([]string, 0, len(claimants))
	for range claimants {
		task, err := f.store.CreateTask(f.ctx, model.CreateTask{ProjectID: f.project.ID, ReleaseID: f.release.ID, Title: "task"})
		if err != nil {
			t.Fatal(err)
		}
		taskIDs = append(taskIDs, task.ID)
	}
	active := "in_progress"
	if _, err := f.store.UpdateRelease(f.ctx, f.release.ID, model.UpdateRelease{Status: &active}); err != nil {
		t.Fatal(err)
	}
	tasks := service.NewTaskService(service.DepsFromFullStore(f.store))
	for i, claimant := range claimants {
		if _, err := tasks.TransitionTask(f.ctx, taskIDs[i], service.TaskTransitionCommand{Status: model.TaskStatusClaimed, Force: true, SkipAudit: true, ClaimedBy: claimant}); err != nil {
			t.Fatalf("claim task %d: %v", i, err)
		}
	}
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{ReviewerID: "independent-reader"})
	requireAttestRule(t, err, "reviewer_is_claimant")
}

func TestCodeAttestRefusesDeclaredImplementerModel(t *testing.T) {
	f := newAttestFixture(t)
	f.useImplementerModels(t, []string{"author-model"})
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{ReviewerKind: "agent", Model: "author-model"})
	requireAttestRule(t, err, "implementer_model")
}

// requireNoAttestEvidence refuses a submission and asserts the pending
// attempt is untouched: still bound, no result linked, no evidence row added.
func requireNoAttestEvidence(t *testing.T, f *attestFixture, cmd service.CodeAttestCommand) {
	t.Helper()
	attempt, err := f.port.LatestReleaseReviewAttempt(f.ctx, f.release.ID, attestSlotID)
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.store.ListReviewResults(f.ctx, storage.ReviewResultFilter{ReleaseID: f.release.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.attest(t, cmd)
	requireAttestRule(t, err, "reviewer_model_invalid")
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("refusal cause = %v, want model.ErrInvalid", err)
	}
	after, err := f.store.ListReviewResults(f.ctx, storage.ReviewResultFilter{ReleaseID: f.release.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("refusal wrote an evidence row: %d -> %d", len(before), len(after))
	}
	latest, err := f.port.LatestReleaseReviewAttempt(f.ctx, f.release.ID, attestSlotID)
	if err != nil {
		t.Fatal(err)
	}
	if latest.AttemptID != attempt.AttemptID || latest.State != model.ReleaseReviewAttemptBound || latest.ResultID != "" {
		t.Fatalf("refusal changed the pending attempt: %+v", latest)
	}
}

// TestReleaseCodeAttestRefusesAgentWithoutModel pins the HIGH seam: an agent
// reviewer that omits its model must not skip the implementer-model
// independence check by naming no model at all.
func TestReleaseCodeAttestRefusesAgentWithoutModel(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	requireNoAttestEvidence(t, f, service.CodeAttestCommand{ReviewerKind: "agent", Model: ""})
}

// TestReleaseCodeAttestRefusesHumanWithModel pins the converse: a human
// reviewer must not name a model.
func TestReleaseCodeAttestRefusesHumanWithModel(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	requireNoAttestEvidence(t, f, service.CodeAttestCommand{ReviewerKind: "human", Model: "second-model"})
}

func TestCodeAttestRefusesMissingPriorSlot(t *testing.T) {
	f := newAttestFixture(t)
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_step_required")
}

func TestCodeAttestRecordsHumanTrustKind(t *testing.T) {
	for _, reviewerKind := range []string{"agent", "human"} {
		t.Run(reviewerKind, func(t *testing.T) {
			f := newAttestFixture(t)
			f.completePriorStatic(t)
			f.admitBound(t, attestSlotID, nil)
			cmd := service.CodeAttestCommand{ReviewerKind: reviewerKind}
			if reviewerKind == "agent" {
				cmd.Model = "independent-model"
			}
			result, err := f.attest(t, cmd)
			if err != nil {
				t.Fatal(err)
			}
			evidence, err := releasecode.DecodeReviewEvidence(result.Result.EvidenceJSON)
			if err != nil {
				t.Fatal(err)
			}
			if evidence.TrustKind != "human" {
				t.Fatalf("stored trust kind = %q, want human", evidence.TrustKind)
			}
			if evidence.ReviewerKind != reviewerKind {
				t.Fatalf("stored reviewer kind = %q, want %q", evidence.ReviewerKind, reviewerKind)
			}
		})
	}
}

func TestCodeAttestRefusesPriorSlotDifferentHead(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStaticWith(t, func(r *reviewer.Request) { r.HeadCommit = strings.Repeat("c", 40) })
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_step_scope_mismatch")
}

func TestCodeAttestRefusesPriorSlotDifferentBase(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStaticWith(t, func(r *reviewer.Request) { r.BaseRef = strings.Repeat("d", 40) })
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_step_scope_mismatch")
}

func TestCodeAttestRefusesPriorSlotDifferentRoster(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStaticWith(t, func(r *reviewer.Request) {
		r.Roster.Files = []reviewer.File{{Path: "b.go", Status: "A", Bytes: 12, SHA256: strings.Repeat("f", 64)}}
	})
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_step_scope_mismatch")
}

func TestCodeAttestRefusesPriorSlotDifferentGuidance(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStaticWith(t, func(r *reviewer.Request) { r.Guidance = "Check something else" })
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_step_scope_mismatch")
}

func TestCodeAttestRefusesPriorSlotDifferentPolicy(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStaticWith(t, func(r *reviewer.Request) { r.PolicySHA256 = strings.Repeat("f", 64) })
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_step_scope_mismatch")
}

// TestReleaseCodeAttestRefusesPriorStepFromAnotherRoot pins the HIGH seam: a
// pending attestation opened from root A must never accept a finalized prior
// step completed from root B at the same head. The shared comparator must
// compare Root; dropping it lets this submission finalize.
func TestReleaseCodeAttestRefusesPriorStepFromAnotherRoot(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStaticWith(t, func(r *reviewer.Request) { r.Root = "/project-elsewhere" })
	f.admitBound(t, attestSlotID, nil)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_step_scope_mismatch")
}

// TestReleaseCodeAttestRefusesPolicyDigestMismatch pins the MEDIUM seam: the
// submitted policy must be the one the pending attempt was bound to, refused
// before the prior-step and independence checks consume it.
func TestReleaseCodeAttestRefusesPolicyDigestMismatch(t *testing.T) {
	f := newAttestFixture(t)
	// No prior static row: absent the digest check the submission would be
	// refused as prior_step_required, so this asserts the check runs first.
	f.admitBound(t, attestSlotID, nil)
	other := f.policy
	other.ImplementerModels = []string{"author-model"}
	_, err := f.attest(t, service.CodeAttestCommand{Policy: other})
	requireAttestRule(t, err, "policy_mismatch")
}

func TestCodeAttestRefusesScopeUnknownPriorSlot(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	if _, err := f.native.DB().ExecContext(f.ctx, `UPDATE release_review_attempts SET request_json = NULL WHERE slot = ?`, staticSlotID); err != nil {
		t.Fatal(err)
	}
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "prior_scope_unknown")
}

func TestCodeAttestRefusesScopeUnknownPendingAttempt(t *testing.T) {
	f := newAttestFixture(t)
	f.completePriorStatic(t)
	f.admitOnly(t, attestSlotID)
	_, err := f.attest(t, service.CodeAttestCommand{})
	requireAttestRule(t, err, "pending_scope_unknown")
}
