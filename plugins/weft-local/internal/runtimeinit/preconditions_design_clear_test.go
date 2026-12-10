package runtimeinit

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	plangate "wefthq.dev/weft/plugins/weft-local/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	domainstorage "wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

type approvalHistoryStub struct {
	storage.StatusLogStore
	rows []model.StatusTransition
	err  error
}

func (s approvalHistoryStub) ListStatusTransitions(_ context.Context, _ storage.StatusLogFilter) ([]model.StatusTransition, error) {
	return s.rows, s.err
}

type approvalReviewsStub struct {
	domainstorage.DesignAttestationReader
	domainstorage.DesignApprovalGrandfatherReader
	storage.ReviewResultStore
	storage.DesignStore
	rows []model.ReviewResult
	err  error
}

func (s approvalReviewsStub) ListReviewResults(_ context.Context, _ storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	return s.rows, s.err
}

func (s approvalReviewsStub) GetDesignByTaskID(context.Context, string) (*model.Design, error) {
	if s.err != nil {
		return nil, s.err
	}
	return nil, model.ErrNotFound
}

func attestedApprovalStore(t *testing.T) (*sqlite.SQLiteStore, string) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlite.New(filepath.Join(root, "approval.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "attested fixture"})
	if err != nil {
		t.Fatal(err)
	}
	tasks := service.NewTaskService(service.DepsFromFullStore(store))
	task, err := tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "attested design", NeedsDesign: true})
	if err != nil {
		t.Fatal(err)
	}
	content := `<problem_analysis>context</problem_analysis><proposed_solution>existing solution<alternatives_considered>other</alternatives_considered></proposed_solution><implementation_plan>implement<phases>test</phases></implementation_plan><technical_decisions>reuse</technical_decisions><testing_strategy>verify</testing_strategy><risk_assessment>compatibility</risk_assessment>`
	design, err := store.CreateDesign(ctx, model.CreateDesign{TaskID: task.ID, Content: content, Author: "author"})
	if err != nil {
		t.Fatal(err)
	}
	structural, err := designgate.NewDesignReviewPipeline("local", service.NewKnowledgeService(store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(content), TaskID: task.ID, ProjectID: task.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, structural)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.NewDesignAttestationService(store, tasks).Attest(ctx, service.DesignAttestationCommand{TaskID: task.ID, StructuralReviewID: receipt.ID, ReviewerID: "reviewer", ReviewerKind: "agent", Verdict: "APPROVED"})
	if err != nil {
		t.Fatal(err)
	}
	return store, task.ID
}

func TestApprovedDesignIfRequired_AuditEvidence(t *testing.T) {
	entered := model.StatusTransition{ToStatus: "needs_design"}
	clear := model.StatusTransition{FromStatus: "needs_design", ToStatus: "todo", ChangedBy: "operator", Reason: taskaudit.DesignClearReasonPrefix + "handoff"}
	handoff := model.StatusTransition{FromStatus: "todo", ToStatus: "claimed", ChangedBy: "claimant", Reason: taskaudit.DesignHandoffReasonPrefix + "operator" + taskaudit.HandoffActorReasonSeparator + "handoff"}
	approved := []model.ReviewResult{{ReviewType: model.ReviewTypeDesign, Verdict: model.ReviewVerdictApproved}}
	changed := func(row model.StatusTransition, actor, reason string) model.StatusTransition {
		row.ChangedBy = actor
		row.Reason = reason
		return row
	}
	wrongEdge := clear
	wrongEdge.FromStatus = "claimed"
	wrongTarget := handoff
	wrongTarget.ToStatus = "in_progress"
	for _, tc := range []struct {
		name            string
		history         []model.StatusTransition
		reviews         []model.ReviewResult
		allow, recorded bool
	}{
		{"transition-clear-oldest-first", []model.StatusTransition{entered, clear}, nil, false, true},
		{"transition-clear-newest-first", []model.StatusTransition{clear, {ToStatus: "claimed"}, entered}, nil, false, true},
		{"consumed-handoff", []model.StatusTransition{entered, handoff}, nil, false, true},
		{"no-clear", []model.StatusTransition{entered}, nil, false, false},
		{"no-design-history", []model.StatusTransition{handoff}, nil, true, false},
		{"approved-with-clear", []model.StatusTransition{entered, clear}, approved, true, false},
		{"approved-without-clear", []model.StatusTransition{entered}, approved, true, false},
		{"code-approval-is-not-design", []model.StatusTransition{entered, clear}, []model.ReviewResult{{ReviewType: model.ReviewTypeCode, Verdict: model.ReviewVerdictApproved}}, false, true},
		{"rejected-design", []model.StatusTransition{entered, clear}, []model.ReviewResult{{ReviewType: model.ReviewTypeDesign, Verdict: model.ReviewVerdictRejected}}, false, true},
		{"actor-only", []model.StatusTransition{entered, changed(clear, "operator", taskaudit.DesignClearReasonPrefix)}, nil, false, false},
		{"reason-only", []model.StatusTransition{entered, changed(clear, "", clear.Reason)}, nil, false, false},
		{"blank-actor", []model.StatusTransition{entered, changed(clear, " \t", clear.Reason)}, nil, false, false},
		{"blank-reason", []model.StatusTransition{entered, changed(clear, "operator", taskaudit.DesignClearReasonPrefix+" \t")}, nil, false, false},
		{"split-pair", []model.StatusTransition{entered, changed(clear, "operator", taskaudit.DesignClearReasonPrefix), changed(clear, "", clear.Reason)}, nil, false, false},
		{"wrong-clear-edge", []model.StatusTransition{entered, wrongEdge}, nil, false, false},
		{"generic-clear-reason", []model.StatusTransition{entered, changed(clear, "operator", "design clear authorised")}, nil, false, false},
		{"handoff-no-claimant", []model.StatusTransition{entered, changed(handoff, "", handoff.Reason)}, nil, false, false},
		{"handoff-no-actor", []model.StatusTransition{entered, changed(handoff, "claimant", taskaudit.DesignHandoffReasonPrefix+taskaudit.HandoffActorReasonSeparator+"reason")}, nil, false, false},
		{"handoff-no-reason", []model.StatusTransition{entered, changed(handoff, "claimant", taskaudit.DesignHandoffReasonPrefix+"operator"+taskaudit.HandoffActorReasonSeparator)}, nil, false, false},
		{"handoff-no-separator", []model.StatusTransition{entered, changed(handoff, "claimant", taskaudit.DesignHandoffReasonPrefix+"operator")}, nil, false, false},
		{"handoff-blank-actor", []model.StatusTransition{entered, changed(handoff, "claimant", taskaudit.DesignHandoffReasonPrefix+" "+taskaudit.HandoffActorReasonSeparator+"reason")}, nil, false, false},
		{"handoff-blank-reason", []model.StatusTransition{entered, changed(handoff, "claimant", taskaudit.DesignHandoffReasonPrefix+"operator"+taskaudit.HandoffActorReasonSeparator+" \t")}, nil, false, false},
		{"wrong-handoff-target", []model.StatusTransition{entered, wrongTarget}, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := any(approvalReviewsStub{rows: tc.reviews})
			id := "subject"
			if tc.allow && len(tc.reviews) > 0 {
				provider, id = attestedApprovalStore(t)
			}
			check := approvedDesignIfRequired(preconditionStores{statusLog: approvalHistoryStub{rows: tc.history}, reviewResult: approvalReviewsStub{rows: tc.reviews}, approvalPorts: preconditionStoresFromProvider(provider).approvalPorts})
			err := check(context.Background(), process.TransitionSubject{ID: id})
			if tc.allow {
				if err != nil {
					t.Fatalf("want admission, got %v", err)
				}
				return
			}
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("want ErrInvalid refusal, got %v", err)
			}
			if got := strings.Contains(err.Error(), "an audited design clear (design_cleared_by + design_cleared_reason) is recorded"); got != tc.recorded {
				t.Errorf("recorded clear = %v, want %v: %v", got, tc.recorded, err)
			}
			for _, want := range []string{"designs review", "audited operator override approval", "recorded separately from a review"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal missing %q: %v", want, err)
				}
			}
		})
	}
}

func TestApprovedDesignIfRequired_ClearDoesNotBypassEvidenceFailures(t *testing.T) {
	readErr := errors.New("evidence read failed")
	history := []model.StatusTransition{{ToStatus: "needs_design"}, {FromStatus: "needs_design", ToStatus: "todo", ChangedBy: "operator", Reason: taskaudit.DesignClearReasonPrefix + "handoff"}}
	for _, tc := range []struct {
		name    string
		stores  preconditionStores
		cause   error
		message string
	}{
		{"history-read-error", preconditionStores{statusLog: approvalHistoryStub{rows: history, err: readErr}, reviewResult: approvalReviewsStub{}}, readErr, "checking design history"},
		{"missing-review-store", preconditionStores{statusLog: approvalHistoryStub{rows: history}}, model.ErrInvalid, "review result store is unavailable"},
		{"review-read-error", preconditionStores{statusLog: approvalHistoryStub{rows: history}, reviewResult: approvalReviewsStub{err: readErr}, approvalPorts: preconditionStoresFromProvider(approvalReviewsStub{err: readErr}).approvalPorts}, readErr, "checking design approval evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := approvedDesignIfRequired(tc.stores)(context.Background(), process.TransitionSubject{ID: "subject"})
			if !errors.Is(err, tc.cause) {
				t.Fatalf("want wrapped %v, got %v", tc.cause, err)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Errorf("missing evidence failure diagnostic: %v", err)
			}
			if strings.Contains(err.Error(), "has no approved design review") || strings.Contains(err.Error(), "UNDETERMINED") {
				t.Errorf("read failure misclassified: %v", err)
			}
		})
	}
}

func TestApprovedDesignIfRequired_PlanCoverageDoesNotGrantAuthority(t *testing.T) {
	ctx := context.Background()
	findings, err := plangate.NewDesignCoverageGate().Check(ctx, plangate.PlanInput{Tasks: []plangate.PlanTask{{ID: "subject", Title: "designed work", Description: "Implement the reviewed interface", Status: "design_ready"}}})
	if err != nil || len(findings) != 0 {
		t.Fatalf("advisory coverage control: %+v / %v", findings, err)
	}
	stores := preconditionStores{statusLog: approvalHistoryStub{rows: []model.StatusTransition{{ToStatus: "needs_design"}}}, reviewResult: approvalReviewsStub{}, approvalPorts: preconditionStoresFromProvider(approvalReviewsStub{}).approvalPorts}
	if err := approvedDesignIfRequired(stores)(ctx, process.TransitionSubject{ID: "subject"}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("advisory coverage granted implementation: %v", err)
	}
}
