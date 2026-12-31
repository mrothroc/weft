package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/inputvalidator"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
)

// ArtifactHookService is invoked inside the task coordinator's fenced transaction.
// It never uses DesignService's optional, best-effort automatic transition port.
type ArtifactHookService struct {
	proof *inRunAttestationProof
	Store storage.Store
	Tasks *TaskService
}

func designArtifactRevision(d *model.Design) string {
	return designapproval.ArtifactRevision(d)
}
func (s ArtifactHookService) Invoke(ctx context.Context, r executor.ArtifactRequest, actor string) (executor.ArtifactAck, error) {
	a := executor.ArtifactAck{Version: 1, Phase: r.Phase, Binding: r.Binding, OperationKey: r.OperationKey, InputDigest: r.InputDigest}
	fail := func(reason string, err error) (executor.ArtifactAck, error) {
		return a, executor.ArtifactFailure(reason, err)
	}
	if r.Binding.Actor != actor || actor == "" {
		return fail("ARTIFACT_IDENTITY_MISMATCH", nil)
	}
	if r.Hook.Handler == executor.StageInputHandler {
		return s.implementationInput(ctx, r, a)
	}
	if r.Hook.Handler == "design.attest" {
		return s.attestDesign(ctx, r, actor)
	}
	if r.Hook.Handler != "design.store_review" {
		return fail("ARTIFACT_HOOK_UNAVAILABLE", nil)
	}
	d, err := s.Store.GetDesignByTaskID(ctx, r.Binding.TaskRef)
	if err != nil && !errors.Is(err, model.ErrNotFound) {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	if errors.Is(err, model.ErrNotFound) {
		d = nil
	}
	if d != nil {
		a.StoredRef = d.ID
		a.Revision = designArtifactRevision(d)
	}
	if r.Phase == "read" {
		if d == nil || r.StoredRef != d.ID || r.ExpectedRevision != a.Revision {
			return fail("ARTIFACT_REVISION_CONFLICT", nil)
		}
		if reader, ok := s.Store.(storage.DesignAttestationContextReader); ok {
			receipt, e := reader.GetLatestStructuralDesignReview(ctx, d.ID, model.DesignRevision{ContentSHA: pluginreview.DesignContentSHA(d.Content), DesignUpdatedAt: timefmt.Format(d.UpdatedAt)})
			if e == nil && receipt != nil {
				a.Receipt = receipt.ID
			}
		}
		a.Files = []executor.ArtifactFile{{Name: "stored", Content: []byte(d.Content), Digest: pluginreview.DesignContentSHA(d.Content)}}
		return a, nil
	}
	if d != nil && d.Status != string(model.DesignStatusDraft) {
		remedy := "ask the operator to start a new design cycle"
		if d.Status == string(model.DesignStatusApproved) {
			remedy = "use the approved implementation path or " + remedy
		}
		return fail("ARTIFACT_REVISION_CONFLICT", fmt.Errorf("design %q by %.128q is %q; %s", d.ID, d.Author, d.Status, remedy))
	}
	if d != nil && d.Author != actor {
		task, err := s.Store.GetTask(ctx, d.TaskID)
		if err != nil {
			return fail("ARTIFACT_HOOK_FAILED", err)
		}
		if task.ClaimedBy != "" && task.ClaimedBy != actor {
			return fail("ARTIFACT_REVISION_CONFLICT", fmt.Errorf("draft %q by %.128q is held by %.128q; wait for the claimant to release it before redispatching", d.ID, d.Author, task.ClaimedBy))
		}
		allowed, err := sqlite.ReplaceFailedDraft(ctx, s.Store, d, a.Revision, r)
		if err != nil {
			return fail("ARTIFACT_HOOK_FAILED", err)
		}
		if !allowed {
			return fail("ARTIFACT_REVISION_CONFLICT", fmt.Errorf("draft %q belongs to %.128q; ask the operator to inspect the original publication, failure and release, or discard the draft with `designs delete`; warning: designs delete can remove linked attestations", d.ID, d.Author))
		}
		// The old ID stays readable. Publish creates a new authorship cycle.
		d = nil
	}
	if r.Phase == "prepare" {
		return a, nil
	}
	if r.Phase != "publish" {
		return fail("ARTIFACT_BINDING_INVALID", nil)
	}
	if r.ExpectedRevision != a.Revision {
		return fail("ARTIFACT_REVISION_CONFLICT", nil)
	}
	sections := map[string]string{}
	required := shareddesigns.RequiredSections()
	total := 0
	for _, f := range r.Files {
		if !slices.Contains(required, f.Name) || sections[f.Name] != "" {
			return fail("ARTIFACT_DECLARATION_INVALID", nil)
		}
		if !utf8.Valid(f.Content) || strings.TrimSpace(string(f.Content)) == "" {
			return fail("ARTIFACT_EMPTY", nil)
		}
		total += len(f.Content)
		if len(f.Content) > executor.MaxArtifactBytes || total > executor.MaxArtifactBundleBytes {
			return fail("ARTIFACT_TOO_LARGE", nil)
		}
		sections[f.Name] = string(f.Content)
	}
	if len(sections) != len(required) {
		return fail("ARTIFACT_MISSING", nil)
	}
	content := shareddesigns.AssembleSections(sections, shareddesigns.StripperFunc(func(text string) shareddesigns.FramingResult {
		clean := inputvalidator.StripFraming(text)
		return shareddesigns.FramingResult{Cleaned: clean.Cleaned, Stripped: clean.Stripped}
	}))
	if err := shareddesigns.ValidateAssembled(content); err != nil {
		return fail("ARTIFACT_EMPTY", err)
	}
	designs := NewDesignService(s.Store)
	if d == nil {
		d, err = designs.Create(ctx, model.CreateDesign{TaskID: r.Binding.TaskRef, Content: content, Author: actor})
	} else {
		d, err = designs.Update(ctx, d.ID, model.UpdateDesign{Content: &content, ExpectedUpdatedAt: &d.UpdatedAt})
	}
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	// Readback binds acknowledgment to persisted authorship, rather than trusting
	// a requested author label or a service implementation's returned object.
	d, err = s.Store.GetDesign(ctx, d.ID)
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	if d.Author != actor {
		return fail("ARTIFACT_IDENTITY_MISMATCH", nil)
	}
	task, err := s.Store.GetTask(ctx, d.TaskID)
	if err != nil {
		return fail("ARTIFACT_LIFECYCLE_REFUSED", err)
	}
	// Use the fenced transaction to avoid re-entering the root SQLite handle.
	pipeline := designgate.NewDesignReviewPipeline("local", NewKnowledgeService(s.Store).SearchDesignDecisions)
	structural, err := pipeline.Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(d.Content), TaskID: d.TaskID, ProjectID: task.ProjectID})
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	if structural.UnableToEvaluate {
		return fail("ARTIFACT_HOOK_FAILED", errors.New(structural.Summary))
	}
	receipt, err := NewReviewResultService(s.Store).RecordStructuralDesignReview(ctx, d, structural)
	if err != nil {
		return fail("ARTIFACT_HOOK_FAILED", err)
	}
	for _, target := range []model.TaskStatus{model.TaskStatusNeedsDesign, model.TaskStatusDesignReady} {
		if task.Status == model.TaskStatusDesignReady {
			break
		}
		if target == model.TaskStatusNeedsDesign && task.Status != model.TaskStatusClaimed {
			continue
		}
		task, err = s.Tasks.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: target, ChangedBy: actor, ExpectedUpdatedAt: &task.UpdatedAt, Reason: "artifact hook structural review " + receipt.ID, RequireAudit: true})
		if err != nil {
			return fail("ARTIFACT_LIFECYCLE_REFUSED", err)
		}
	}
	task, err = s.Store.GetTask(ctx, d.TaskID)
	if err != nil || task.Status != model.TaskStatusDesignReady {
		return fail("ARTIFACT_LIFECYCLE_REFUSED", err)
	}
	a.StoredRef = d.ID
	a.Revision = designArtifactRevision(d)
	a.Receipt = receipt.ID
	a.LifecycleAcknowledged = true
	a.LifecycleSatisfied = true
	a.Review = "pending"
	if structural.Disposition != pluginreview.StructuralPreconditionPassed {
		a.Review = "revision_required"
		artifactFindings(&a, structural.Findings)
	}
	return a, nil
}
