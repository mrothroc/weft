package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func attestationFixture(t *testing.T, status model.TaskStatus) (*DesignAttestationService, *sqlite.SQLiteStore, *model.Task, *model.Design, DesignAttestationCommand) {
	t.Helper()
	tasks, store, task := b4ServiceFixture(t)
	var err error
	if status == model.TaskStatusCompleted {
		task = prepareCheckedB5Task(t, tasks, store, task.ID)
	}
	if status != task.Status {
		task, err = tasks.TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: status, Force: true, SkipAudit: true, ClaimedBy: "claimant"})
		if err != nil {
			t.Fatal(err)
		}
	}
	if status == model.TaskStatusClaimed {
		_, err = store.CreateStatusTransition(context.Background(), model.CreateStatusTransition{TaskID: task.ID, FromStatus: "todo", ToStatus: "needs_design", ChangedBy: "author", Reason: "design cycle"})
		if err != nil {
			t.Fatal(err)
		}
	}
	design, err := store.CreateDesign(context.Background(), model.CreateDesign{TaskID: task.ID, Content: "reviewed artifact", Author: "author"})
	if err != nil {
		t.Fatal(err)
	}
	receipt := attestationStructural(t, store, design, pluginreview.StructuralPreconditionPassed)
	c := DesignAttestationCommand{TaskID: task.ID, StructuralReviewID: receipt.ID, ReviewerID: "reviewer", ReviewerKind: "agent", Verdict: model.DesignAttestationApproved}
	return NewDesignAttestationService(store, tasks), store, task, design, c
}

func attestationStructural(t *testing.T, store *sqlite.SQLiteStore, design *model.Design, verdict string) *model.ReviewResult {
	t.Helper()
	r, err := NewReviewResultService(store).RecordStructuralDesignReview(context.Background(), design, &pluginreview.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: verdict, ChecksRun: []string{pluginreview.KBConstraintCheckName}, CheckResults: []pluginreview.StructuralCheck{{Name: pluginreview.KBConstraintCheckName, Completed: true}}, Findings: []pluginreview.Finding{}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func requireAttestationRule(t *testing.T, err error, rule string) {
	t.Helper()
	var refusal *designapproval.Refusal
	if !errors.As(err, &refusal) || refusal.Rule != rule {
		t.Fatalf("expected rule %s, got %v", rule, err)
	}
}

func TestDesignAttestationService_BothVerdictsAndAllowedStates(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusDesignReady, model.TaskStatusNeedsDesign, model.TaskStatusClaimed} {
		for _, verdict := range []string{model.DesignAttestationApproved, model.DesignAttestationNeedsRevision} {
			t.Run(string(status)+"/"+verdict, func(t *testing.T) {
				svc, store, task, design, c := attestationFixture(t, status)
				beforeHistory := b4ServiceHistory(t, store, task.ID)
				if got := b4ServiceGet(t, store, task.ID); got.Status != status {
					t.Fatal("structural review changed state")
				}
				c.Verdict = verdict
				c.ReviewerKind = "human"
				if verdict == model.DesignAttestationNeedsRevision {
					c.Findings = []pluginreview.Finding{{Message: " revise argument ", Severity: "MEDIUM"}}
				}
				result, err := svc.Attest(context.Background(), c)
				if err != nil {
					t.Fatal(err)
				}
				got := b4ServiceGet(t, store, task.ID)
				saved, err := store.GetDesign(context.Background(), design.ID)
				if err != nil {
					t.Fatal(err)
				}
				expectedTask := model.TaskStatusReadyForImplementation
				expectedDesign := string(model.DesignStatusApproved)
				edges := 1
				if status == model.TaskStatusNeedsDesign {
					edges = 2
				}
				if status == model.TaskStatusClaimed {
					edges = 3
				}
				if verdict == model.DesignAttestationNeedsRevision {
					expectedTask = model.TaskStatusNeedsDesign
					expectedDesign = string(model.DesignStatusDraft)
					edges = 1
					if status == model.TaskStatusNeedsDesign {
						edges = 0
					}
					if !reflect.DeepEqual(saved, design) {
						t.Fatal("negative verdict changed design")
					}
				}
				if got.Status != expectedTask || saved.Status != expectedDesign || result.Idempotent || !reflect.DeepEqual(got, result.Task) || !reflect.DeepEqual(saved, result.Design) {
					t.Fatalf("wrong adjudication: %+v", result)
				}
				if edges == 0 {
					b4ServiceSame(t, task, got)
				}
				if got.ClaimedBy != task.ClaimedBy || !reflect.DeepEqual(got.ClaimedAt, task.ClaimedAt) || got.AssignedTo != task.AssignedTo {
					t.Fatal("attestation changed claimant/assignment")
				}
				read, err := store.GetDesignAttestation(context.Background(), result.Attestation.ID)
				if err != nil || !reflect.DeepEqual(read, result.Attestation) {
					t.Fatalf("readback: %+v %v", read, err)
				}
				if read.StructuralReviewID != c.StructuralReviewID || read.DesignRevision.ContentSHA != pluginreview.DesignContentSHA(design.Content) || read.DesignRevision.DesignUpdatedAt != timefmt.Format(design.UpdatedAt) || read.AppliedDesignUpdatedAt != timefmt.Format(saved.UpdatedAt) || read.ReviewerKind != "human" || read.DesignAuthor != "author" || read.TaskClaimant != task.ClaimedBy {
					t.Fatalf("unbound persisted evidence: %+v", read)
				}
				history := b4ServiceHistory(t, store, task.ID)
				if len(history) != len(beforeHistory)+edges {
					t.Fatalf("wrong audit edges: %+v", history)
				}
				for _, h := range history[len(beforeHistory):] {
					if h.ChangedBy != c.ReviewerID || !strings.Contains(h.Reason, read.ID) || !strings.Contains(h.Reason, c.StructuralReviewID) || !strings.Contains(h.Reason, c.Verdict) {
						t.Fatalf("missing attestation audit: %+v", h)
					}
				}
				resolved, err := designapproval.ResolveCurrent(context.Background(), designapproval.PortsFromStore(store), task.ID)
				if err != nil || resolved.ApprovalValid != (verdict == model.DesignAttestationApproved) {
					t.Fatalf("approval reader: %+v %v", resolved, err)
				}
			})
		}
	}
}

func TestDesignAttestationService_IndependenceAuthorUnclaimed(t *testing.T) {
	svc, store, task, _, c := attestationFixture(t, model.TaskStatusDesignReady)
	if task.ClaimedBy != "" {
		t.Fatal("must exercise author on unclaimed task")
	}
	c.ReviewerID = "  author\t"
	c.ReviewerKind = "human"
	_, err := svc.Attest(context.Background(), c)
	requireAttestationRule(t, err, "reviewer_not_design_author")
	rows, err := store.ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{TaskID: task.ID})
	if err != nil || len(rows) != 0 {
		t.Fatal("self-attestation persisted")
	}
}
func TestDesignAttestationService_IndependenceClaimantNotAuthor(t *testing.T) {
	svc, store, task, design, c := attestationFixture(t, model.TaskStatusClaimed)
	if task.ClaimedBy == design.Author {
		t.Fatal("claimant must differ from author")
	}
	c.ReviewerID = " claimant "
	_, err := svc.Attest(context.Background(), c)
	requireAttestationRule(t, err, "reviewer_not_task_claimant")
	rows, err := store.ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{TaskID: task.ID})
	if err != nil || len(rows) != 0 {
		t.Fatal("claimant attestation persisted")
	}
}

func TestDesignAttestationService_RejectsSourceStates(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusTodo, model.TaskStatusReadyForImplementation, model.TaskStatusInProgress, model.TaskStatusBlocked, model.TaskStatusWaitingForHuman, model.TaskStatusEscalated, model.TaskStatusVerified, model.TaskStatusReviewing, model.TaskStatusCompleted, model.TaskStatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			svc, _, _, _, c := attestationFixture(t, status)
			_, err := svc.Attest(context.Background(), c)
			requireAttestationRule(t, err, "attestation_source_state")
			if !strings.Contains(err.Error(), string(status)) {
				t.Fatal("refusal omitted state")
			}
		})
	}
	for _, arm := range []string{"approved", "rejected", "locked", "claimed_without_origin", "claimed_after_implementation", "missing_author"} {
		t.Run(arm, func(t *testing.T) {
			status := model.TaskStatusDesignReady
			if strings.HasPrefix(arm, "claimed_") {
				status = model.TaskStatusClaimed
			}
			svc, store, task, design, c := attestationFixture(t, status)
			switch arm {
			case "approved", "rejected":
				if _, err := store.DB().Exec(`UPDATE designs SET status=? WHERE id=?`, arm, design.ID); err != nil {
					t.Fatal(err)
				}
			case "locked":
				lock := "locker"
				if _, err := store.UpdateTask(context.Background(), task.ID, model.UpdateTaskData{LockedBy: &lock, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
					t.Fatal(err)
				}
			case "claimed_without_origin":
				if _, err := store.DB().Exec(`DELETE FROM task_status_log WHERE task_id=?`, task.ID); err != nil {
					t.Fatal(err)
				}
			case "claimed_after_implementation":
				if _, err := store.CreateStatusTransition(context.Background(), model.CreateStatusTransition{TaskID: task.ID, FromStatus: "claimed", ToStatus: "in_progress", ChangedBy: "claimant"}); err != nil {
					t.Fatal(err)
				}
			case "missing_author":
				if _, err := store.DB().Exec(`UPDATE designs SET author='' WHERE id=?`, design.ID); err != nil {
					t.Fatal(err)
				}
			}
			_, err := svc.Attest(context.Background(), c)
			rule := "attestation_source_state"
			if arm == "missing_author" {
				rule = "design_author_required"
			}
			requireAttestationRule(t, err, rule)
		})
	}
}

func TestDesignAttestationService_RevisionAndLatestStructuralReceipt(t *testing.T) {
	for _, arm := range []string{"same_bytes_replaced", "different_bytes", "latest_negative", "old_pass_receipt", "missing_receipt", "foreign_artifact", "malformed"} {
		t.Run(arm, func(t *testing.T) {
			svc, store, _, design, c := attestationFixture(t, model.TaskStatusDesignReady)
			rule := "design_revision_mismatch"
			switch arm {
			case "same_bytes_replaced", "different_bytes":
				content := design.Content
				if arm == "different_bytes" {
					content += " updated"
				}
				if _, err := store.UpdateDesign(context.Background(), design.ID, model.UpdateDesign{Content: &content}); err != nil {
					t.Fatal(err)
				}
			case "latest_negative":
				attestationStructural(t, store, design, pluginreview.DispositionNeedsRevision)
				rule = "structural_precondition_required"
			case "old_pass_receipt":
				attestationStructural(t, store, design, pluginreview.StructuralPreconditionPassed)
				rule = "structural_precondition_required"
			case "missing_receipt":
				c.StructuralReviewID = "missing"
				rule = ""
			case "foreign_artifact":
				foreignTask, err := store.CreateTask(context.Background(), model.CreateTask{ProjectID: b4ServiceGet(t, store, design.TaskID).ProjectID, Title: "foreign artifact"})
				if err != nil {
					t.Fatal(err)
				}
				foreignDesign, err := store.CreateDesign(context.Background(), model.CreateDesign{TaskID: foreignTask.ID, Content: "foreign", Author: "author"})
				if err != nil {
					t.Fatal(err)
				}
				c.StructuralReviewID = attestationStructural(t, store, foreignDesign, pluginreview.StructuralPreconditionPassed).ID
				rule = "structural_receipt_invalid"
			case "malformed":
				if _, err := store.DB().Exec(`UPDATE review_results SET evidence_json='{' WHERE id=?`, c.StructuralReviewID); err != nil {
					t.Fatal(err)
				}
				rule = "structural_receipt_invalid"
			}
			_, err := svc.Attest(context.Background(), c)
			if rule == "" {
				if !errors.Is(err, model.ErrNotFound) {
					t.Fatalf("missing receipt accepted: %v", err)
				}
			} else {
				requireAttestationRule(t, err, rule)
			}
		})
	}
}

func TestDesignAttestationService_RetryImmutableAndNewRevision(t *testing.T) {
	svc, store, task, design, c := attestationFixture(t, model.TaskStatusDesignReady)
	result, err := svc.Attest(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	before := b4ServiceGet(t, store, task.ID)
	history := b4ServiceHistory(t, store, task.ID)
	retry, err := svc.Attest(context.Background(), c)
	if err != nil || !retry.Idempotent || retry.Attestation.ID != result.Attestation.ID {
		t.Fatalf("exact approval retry: %+v %v", retry, err)
	}
	b4ServiceSame(t, before, b4ServiceGet(t, store, task.ID))
	if !reflect.DeepEqual(history, b4ServiceHistory(t, store, task.ID)) {
		t.Fatal("retry wrote history")
	}
	for _, arm := range []string{"reviewer", "kind", "findings", "negative", "receipt"} {
		changed := c
		switch arm {
		case "reviewer":
			changed.ReviewerID = "other"
		case "kind":
			changed.ReviewerKind = "human"
		case "findings":
			changed.Findings = []pluginreview.Finding{{Message: "new note", Severity: "LOW"}}
		case "negative":
			changed.Verdict = model.DesignAttestationNeedsRevision
			changed.Findings = []pluginreview.Finding{{Message: "revise", Severity: "MEDIUM"}}
		case "receipt":
			changed.StructuralReviewID = "different"
		}
		_, err := svc.Attest(context.Background(), changed)
		requireAttestationRule(t, err, "approved_revision_immutable")
	}
	content := design.Content
	newDesign, err := store.UpdateDesign(context.Background(), design.ID, model.UpdateDesign{Content: &content})
	if err != nil {
		t.Fatal(err)
	}
	if newDesign.Status != string(model.DesignStatusDraft) || newDesign.ReviewedAt != nil {
		t.Fatal("replacement retained approval")
	}
	resolved, err := designapproval.ResolveCurrent(context.Background(), designapproval.PortsFromStore(store), task.ID)
	if err != nil || resolved.ApprovalValid {
		t.Fatalf("replacement resurrected approval: %+v %v", resolved, err)
	}
	_, err = svc.Attest(context.Background(), c)
	requireAttestationRule(t, err, "attestation_source_state")
	tasks := svc.tasks
	if _, err := tasks.TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: model.TaskStatusClaimed, ClaimedBy: "author", Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateStatusTransition(context.Background(), model.CreateStatusTransition{TaskID: task.ID, FromStatus: "claimed", ToStatus: "needs_design", ChangedBy: "author"}); err != nil {
		t.Fatal(err)
	}
	c.StructuralReviewID = attestationStructural(t, store, newDesign, pluginreview.StructuralPreconditionPassed).ID
	newer, err := svc.Attest(context.Background(), c)
	if err != nil || newer.Idempotent || newer.Attestation.ID == result.Attestation.ID {
		t.Fatalf("new revision refused: %+v %v", newer, err)
	}
}

func TestDesignAttestationService_NegativeRetryAndApprovalSupersedes(t *testing.T) {
	svc, store, task, _, c := attestationFixture(t, model.TaskStatusNeedsDesign)
	c.Verdict = model.DesignAttestationNeedsRevision
	c.Findings = []pluginreview.Finding{{Message: " revise ", Severity: "MEDIUM"}}
	result, err := svc.Attest(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	c.Findings[0].Message = "revise"
	c.Findings[0].Severity = "medium"
	retry, err := svc.Attest(context.Background(), c)
	if err != nil || !retry.Idempotent || retry.Attestation.ID != result.Attestation.ID {
		t.Fatalf("negative retry: %+v %v", retry, err)
	}
	c.Findings[0].Message = "another concern"
	other, err := svc.Attest(context.Background(), c)
	if err != nil || other.Idempotent || other.Attestation.Sequence <= result.Attestation.Sequence {
		t.Fatalf("different negative request: %+v %v", other, err)
	}
	c.Verdict = model.DesignAttestationApproved
	c.Findings = nil
	approval, err := svc.Attest(context.Background(), c)
	if err != nil || approval.Task.Status != model.TaskStatusReadyForImplementation {
		t.Fatalf("negative cannot be superseded: %+v %v", approval, err)
	}
	rows, err := store.ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{TaskID: task.ID})
	if err != nil || len(rows) != 3 {
		t.Fatalf("append-only evidence: %+v %v", rows, err)
	}
}

func TestDesignAttestationService_AtomicRollbackEveryWriteStage(t *testing.T) {
	stages := map[string]string{
		"design":         `CREATE TRIGGER fail_attest BEFORE UPDATE ON designs BEGIN SELECT RAISE(ABORT,'injected design failure'); END`,
		"attestation":    `CREATE TRIGGER fail_attest BEFORE INSERT ON design_review_attestations BEGIN SELECT RAISE(ABORT,'injected attestation failure'); END`,
		"task_first":     `CREATE TRIGGER fail_attest BEFORE UPDATE ON tasks WHEN NEW.status='needs_design' BEGIN SELECT RAISE(ABORT,'injected task first failure'); END`,
		"task_middle":    `CREATE TRIGGER fail_attest BEFORE UPDATE ON tasks WHEN NEW.status='design_ready' BEGIN SELECT RAISE(ABORT,'injected task middle failure'); END`,
		"task_last":      `CREATE TRIGGER fail_attest BEFORE UPDATE ON tasks WHEN NEW.status='ready_for_implementation' BEGIN SELECT RAISE(ABORT,'injected task last failure'); END`,
		"history_first":  `CREATE TRIGGER fail_attest BEFORE INSERT ON task_status_log WHEN NEW.to_status='needs_design' BEGIN SELECT RAISE(ABORT,'injected history first failure'); END`,
		"history_middle": `CREATE TRIGGER fail_attest BEFORE INSERT ON task_status_log WHEN NEW.to_status='design_ready' BEGIN SELECT RAISE(ABORT,'injected history middle failure'); END`,
		"history_last":   `CREATE TRIGGER fail_attest BEFORE INSERT ON task_status_log WHEN NEW.to_status='ready_for_implementation' BEGIN SELECT RAISE(ABORT,'injected history last failure'); END`,
	}
	for stage, trigger := range stages {
		t.Run(stage, func(t *testing.T) {
			svc, store, task, design, c := attestationFixture(t, model.TaskStatusClaimed)
			beforeHistory := b4ServiceHistory(t, store, task.ID)
			if _, err := store.DB().Exec(trigger); err != nil {
				t.Fatal(err)
			}
			result, err := svc.Attest(context.Background(), c)
			if err == nil || result != nil || !strings.Contains(err.Error(), "injected") {
				t.Fatalf("%s failure swallowed: %+v %v", stage, result, err)
			}
			b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
			after, err := store.GetDesign(context.Background(), design.ID)
			if err != nil || !reflect.DeepEqual(design, after) {
				t.Fatalf("design changed after %s failure: %+v %v", stage, after, err)
			}
			if !reflect.DeepEqual(beforeHistory, b4ServiceHistory(t, store, task.ID)) {
				t.Fatalf("%s failure left history", stage)
			}
			rows, err := store.ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{TaskID: task.ID})
			if err != nil || len(rows) != 0 {
				t.Fatalf("%s failure left evidence: %+v %v", stage, rows, err)
			}
			if _, err := store.DB().Exec(`DROP TRIGGER fail_attest`); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Attest(context.Background(), c); err != nil {
				t.Fatalf("restored command: %v", err)
			}
		})
	}
}

func TestDesignAttestationService_FindingsValidation(t *testing.T) {
	svc, _, _, _, c := attestationFixture(t, model.TaskStatusDesignReady)
	negative := c
	negative.Verdict = model.DesignAttestationNeedsRevision
	_, err := svc.Attest(context.Background(), negative)
	requireAttestationRule(t, err, "findings_required")
	for _, finding := range []pluginreview.Finding{{Message: " "}, {Message: "x", Severity: "ESCALATE"}, {Message: "x", Line: -1}, {Message: "x", TaskID: "other"}, {Message: "x", Source: "unknown"}, {Message: "x", ActionClass: "ESCALATE"}} {
		c.Findings = []pluginreview.Finding{finding}
		_, err := svc.Attest(context.Background(), c)
		requireAttestationRule(t, err, "findings_invalid")
	}
	c.Findings = nil
	if _, err := svc.Attest(context.Background(), c); err != nil {
		t.Fatalf("optional approved findings: %v", err)
	}
}

func TestDesignAttestationService_ExactRetryRechecksCurrentClaimant(t *testing.T) {
	svc, store, task, _, c := attestationFixture(t, model.TaskStatusDesignReady)
	if _, err := svc.Attest(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.tasks.TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: model.TaskStatusClaimed, ClaimedBy: c.ReviewerID, Force: true}); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Attest(context.Background(), c)
	requireAttestationRule(t, err, "reviewer_not_task_claimant")
	// A later legitimate claim does not rewrite historical approval authority.
	resolved, err := designapproval.ResolveCurrent(context.Background(), designapproval.PortsFromStore(store), task.ID)
	if err != nil || !resolved.ApprovalValid {
		t.Fatalf("claim changed historical authority: %+v %v", resolved, err)
	}
}

// A configured policy is rebound before any speculative approval writes, and
// sees the inserted evidence through its transaction rather than the root.
func TestDesignAttestationService_TransactionPolicySeesApproval(t *testing.T) {
	svc, _, _, _, c := attestationFixture(t, model.TaskStatusDesignReady)
	svc.tasks.precondEval = func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
		t.Fatal("root policy used")
		return nil
	}
	svc.tasks.updatePolicyFactory = func(tx storage.Store) PreconditionEvaluator {
		return func(ctx context.Context, task *model.Task, _, target model.TaskStatus) error {
			if target != model.TaskStatusReadyForImplementation {
				return nil
			}
			result, err := designapproval.ResolveCurrent(ctx, designapproval.PortsFromStore(tx), task.ID)
			if err != nil {
				return err
			}
			if !result.ApprovalValid {
				return errors.New("transaction cannot see approved evidence")
			}
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := svc.Attest(ctx, c); err != nil {
		t.Fatal(err)
	}
}

func TestDesignAttestationService_NegativeRollback(t *testing.T) {
	for _, stage := range []string{"attestation", "task", "history"} {
		t.Run(stage, func(t *testing.T) {
			svc, store, task, design, c := attestationFixture(t, model.TaskStatusClaimed)
			c.Verdict = model.DesignAttestationNeedsRevision
			c.Findings = []pluginreview.Finding{{Message: "revise", Severity: "MEDIUM"}}
			history := b4ServiceHistory(t, store, task.ID)
			table, verb := "design_review_attestations", "INSERT"
			if stage == "task" {
				table, verb = "tasks", "UPDATE"
			}
			if stage == "history" {
				table = "task_status_log"
			}
			if _, err := store.DB().Exec("CREATE TRIGGER fail_negative BEFORE " + verb + " ON " + table + " BEGIN SELECT RAISE(ABORT,'injected negative failure'); END"); err != nil {
				t.Fatal(err)
			}
			result, err := svc.Attest(context.Background(), c)
			if err == nil || result != nil || !strings.Contains(err.Error(), "injected negative failure") {
				t.Fatalf("negative failure swallowed: %+v %v", result, err)
			}
			b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
			after, err := store.GetDesign(context.Background(), design.ID)
			if err != nil || !reflect.DeepEqual(after, design) {
				t.Fatalf("negative rollback changed design: %+v %v", after, err)
			}
			if !reflect.DeepEqual(history, b4ServiceHistory(t, store, task.ID)) {
				t.Fatal("negative rollback left history")
			}
			rows, err := store.ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{TaskID: task.ID})
			if err != nil || len(rows) != 0 {
				t.Fatalf("negative rollback left evidence: %+v %v", rows, err)
			}
		})
	}
}

type cancelAttestationCommit struct{ store *sqlite.SQLiteStore }

func (s cancelAttestationCommit) WithDesignAttestationTx(ctx context.Context, fn func(storage.Store) error) error {
	transactionContext, cancel := context.WithCancel(ctx)
	defer cancel()
	return s.store.WithDesignAttestationTx(transactionContext, func(tx storage.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		// database/sql refuses Commit after its BeginTx context is cancelled.
		cancel()
		return nil
	})
}
func TestDesignAttestationService_CommitFailureDoesNotReturnSuccess(t *testing.T) {
	svc, store, task, design, c := attestationFixture(t, model.TaskStatusClaimed)
	history := b4ServiceHistory(t, store, task.ID)
	svc.store = cancelAttestationCommit{store: store}
	result, err := svc.Attest(context.Background(), c)
	if err == nil || result != nil {
		t.Fatalf("failed commit returned success: %+v %v", result, err)
	}
	b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
	after, err := store.GetDesign(context.Background(), design.ID)
	if err != nil || !reflect.DeepEqual(after, design) {
		t.Fatalf("failed commit left approved design: %+v %v", after, err)
	}
	if !reflect.DeepEqual(history, b4ServiceHistory(t, store, task.ID)) {
		t.Fatal("failed commit left history")
	}
	rows, err := store.ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{TaskID: task.ID})
	if err != nil || len(rows) != 0 {
		t.Fatalf("failed commit left evidence: %+v %v", rows, err)
	}
}

type refuseAttestationEdge struct{}

func (refuseAttestationEdge) IsLegalTransition(from, to string) bool {
	return to != "ready_for_implementation" && ValidTransition(model.TaskStatus(from), model.TaskStatus(to))
}
func TestDesignAttestationService_RefusedProcessEdgeRollsBack(t *testing.T) {
	svc, store, task, design, c := attestationFixture(t, model.TaskStatusNeedsDesign)
	svc.tasks.deps.Process.StateMachine = refuseAttestationEdge{}
	result, err := svc.Attest(context.Background(), c)
	if !errors.Is(err, model.ErrInvalid) || result != nil {
		t.Fatalf("process refusal bypassed: %+v %v", result, err)
	}
	b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
	after, err := store.GetDesign(context.Background(), design.ID)
	if err != nil || !reflect.DeepEqual(after, design) {
		t.Fatalf("process refusal left design approval: %+v %v", after, err)
	}
	rows, err := store.ListDesignAttestations(context.Background(), storage.DesignAttestationFilter{TaskID: task.ID})
	if err != nil || len(rows) != 0 || len(b4ServiceHistory(t, store, task.ID)) != 0 {
		t.Fatalf("process refusal left evidence/history: %+v %v", rows, err)
	}
}

func TestDesignAttestationService_UnsupportedStorageAndInvalidCommand(t *testing.T) {
	svc, _, _, _, c := attestationFixture(t, model.TaskStatusDesignReady)
	unsupported := *svc
	unsupported.store = nil
	_, err := unsupported.Attest(context.Background(), c)
	requireAttestationRule(t, err, "attestation_storage_required")
	for _, arm := range []string{"task_id", "structural_review_id", "reviewer_id", "kind", "verdict"} {
		changed := c
		rule := arm + "_required"
		switch arm {
		case "task_id":
			changed.TaskID = " "
		case "structural_review_id":
			changed.StructuralReviewID = " "
		case "reviewer_id":
			changed.ReviewerID = " "
		case "kind":
			changed.ReviewerKind = "Human"
			rule = "reviewer_kind_invalid"
		case "verdict":
			changed.Verdict = "ESCALATE"
			rule = "verdict_invalid"
		}
		_, err := svc.Attest(context.Background(), changed)
		requireAttestationRule(t, err, rule)
	}
}

func TestDesignAttestationService_ExactApprovalRetryAfterAdvancement(t *testing.T) {
	for _, state := range []model.TaskStatus{model.TaskStatusInProgress, model.TaskStatusCompleted, model.TaskStatusCancelled} {
		t.Run(string(state), func(t *testing.T) {
			svc, store, task, _, c := attestationFixture(t, model.TaskStatusDesignReady)
			initial, err := svc.Attest(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if state == model.TaskStatusCompleted {
				prepareCheckedB5Task(t, svc.tasks, store, task.ID)
			}
			current, err := svc.tasks.TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: state, ClaimedBy: "author", Force: true})
			if err != nil {
				t.Fatal(err)
			}
			history := b4ServiceHistory(t, store, task.ID)
			retry, err := svc.Attest(context.Background(), c)
			if state == model.TaskStatusCancelled {
				requireAttestationRule(t, err, "attestation_source_state")
			} else if err != nil || !retry.Idempotent || retry.Attestation.ID != initial.Attestation.ID {
				t.Fatalf("advanced exact retry: %+v %v", retry, err)
			}
			b4ServiceSame(t, current, b4ServiceGet(t, store, task.ID))
			if !reflect.DeepEqual(history, b4ServiceHistory(t, store, task.ID)) {
				t.Fatal("advanced retry mutated history")
			}
		})
	}
}

func TestDesignAttestationService_ContentReplacementCannotApprove(t *testing.T) {
	svc, store, _, design, c := attestationFixture(t, model.TaskStatusDesignReady)
	initial, err := svc.Attest(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	content := design.Content
	approved := string(model.DesignStatusApproved)
	_, err = store.UpdateDesign(context.Background(), design.ID, model.UpdateDesign{Content: &content, Status: &approved})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("content replacement simultaneously approved: %v", err)
	}
	current, err := store.GetDesign(context.Background(), design.ID)
	if err != nil || !reflect.DeepEqual(current, initial.Design) {
		t.Fatalf("invalid replace wrote design: %+v %v", current, err)
	}
	if err := NewDesignService(store).ValidateUpdate(context.Background(), design.ID, model.UpdateDesign{Content: &content, Status: &approved}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("service validation accepted replace+approval: %v", err)
	}
}

func TestDesignAttestationServiceNilReceiverRefuses(t *testing.T) {
	defer func() {
		if v := recover(); v != nil {
			t.Errorf("nil attestation service panicked: %v", v)
		}
	}()
	var svc *DesignAttestationService
	out, err := svc.Attest(context.Background(), DesignAttestationCommand{TaskID: "task", StructuralReviewID: "receipt", ReviewerID: "reviewer", ReviewerKind: "human", Verdict: "APPROVED"})
	requireAttestationRule(t, err, "attestation_storage_required")
	if out != nil || !errors.Is(err, model.ErrServiceUnavailable) {
		t.Fatalf("nil service not unavailable: %+v / %v", out, err)
	}
}

func TestDesignAttestationServiceUnavailableBeforeInvalidCommand(t *testing.T) {
	for _, svc := range []*DesignAttestationService{nil, {}} {
		out, err := svc.Attest(context.Background(), DesignAttestationCommand{})
		requireAttestationRule(t, err, "attestation_storage_required")
		if out != nil || !errors.Is(err, model.ErrServiceUnavailable) {
			t.Fatalf("unavailable dependency lost priority: %+v / %v", out, err)
		}
	}
}

func TestDesignAttestationService_FindingOpenAPI(t *testing.T) {
	for _, source := range []string{"artifact", "context", ""} {
		t.Run(source, func(t *testing.T) {
			svc, store, _, _, command := attestationFixture(t, model.TaskStatusDesignReady)
			command.Findings = []pluginreview.Finding{{Message: "review note", Severity: " suggestion ", Source: source}}
			result, err := svc.Attest(t.Context(), command)
			if err != nil || len(result.Attestation.Findings) != 1 {
				t.Fatalf("attestation result = %+v, %v", result, err)
			}
			wire, err := json.Marshal(result.Attestation.Findings[0])
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]string
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["severity"] != "LOW" || fields["source"] != source {
				t.Errorf("attestation emitted %s, want LOW severity and %q source", wire, source)
			}
			if _, present := fields["source"]; present != (source != "") {
				t.Errorf("unexpected source presence: %s", wire)
			}
			fields["severity"] = "SUGGESTION"
			delete(fields, "recommendation")
			legacy, err := json.Marshal([]map[string]string{fields})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.DB().ExecContext(t.Context(), "UPDATE design_review_attestations SET findings_json = ? WHERE id = ?", string(legacy), result.Attestation.ID); err != nil {
				t.Fatal(err)
			}
			retry, err := svc.Attest(t.Context(), command)
			if err != nil || !retry.Idempotent || retry.Attestation.ID != result.Attestation.ID || retry.Attestation.Findings[0].Severity != "LOW" {
				t.Fatalf("retry did not preserve legacy evidence: %+v, %v", retry, err)
			}
			var saved string
			err = store.DB().QueryRowContext(t.Context(), "SELECT findings_json FROM design_review_attestations WHERE id = ?", result.Attestation.ID).Scan(&saved)
			if err != nil || saved != string(legacy) {
				t.Errorf("legacy findings changed: %s, %v", saved, err)
			}
		})
	}
}

func TestDesignAttestationRefusesPendingLegacyReceipt(t *testing.T) {
	svc, store, task, design, request := attestationFixture(t, model.TaskStatusDesignReady)
	ctx := t.Context()
	old, err := NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, &pluginreview.StructuralDesignReviewResult{
		ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true,
		Disposition: pluginreview.StructuralPreconditionPassed,
		ChecksRun:   []string{"StructuralGate"},
		CheckResults: []pluginreview.StructuralCheck{
			{Name: "StructuralGate", Completed: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	request.StructuralReviewID = old.ID
	_, err = svc.Attest(ctx, request)
	requireAttestationRule(t, err, "structural_precondition_required")
	after := b4ServiceGet(t, store, task.ID)
	b4ServiceSame(t, task, after)
}

func TestVerdictSeverityValidation(t *testing.T) {
	_, _, _, _, c := attestationFixture(t, model.TaskStatusDesignReady)
	c.Findings = []pluginreview.Finding{{Message: "check"}}
	check := func(raw, want string) {
		t.Helper()
		c.Findings[0].Severity = raw
		got, err := normalizeAttestationCommand(c)
		if err != nil || got.Findings[0].Severity != want {
			t.Fatalf("severity %q: got %v, %v", raw, got.Findings, err)
		}
	}
	for key := range pluginreview.SeverityCost {
		check(strings.ToLower(key), key)
	}
	check(" suggestion ", "LOW")
	for _, verdict := range []string{model.DesignAttestationApproved, model.DesignAttestationNeedsRevision} {
		c.Verdict = verdict
		for _, raw := range []string{"", " ", "\t\n"} {
			c.Findings[0].Severity = raw
			_, err := normalizeAttestationCommand(c)
			requireAttestationRule(t, err, "findings_invalid")
			if !errors.Is(err, model.ErrInvalid) || !errors.Is(err, errInvalidFindingSeverity) || !strings.Contains(err.Error(), "finding 0 has invalid severity") {
				t.Fatalf("verdict %s severity %q missing severity diagnostic: %v", verdict, raw, err)
			}
			for key := range pluginreview.SeverityCost {
				if !strings.Contains(err.Error(), key) {
					t.Errorf("verdict %s severity %q missing %s: %v", verdict, raw, key, err)
				}
			}
		}
	}
	c.Verdict = model.DesignAttestationNeedsRevision
	c.Findings[0].Severity = "major"
	_, err := normalizeAttestationCommand(c)
	requireAttestationRule(t, err, "findings_invalid")
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "finding 0 has invalid severity") {
		t.Fatalf("missing severity diagnostic: %v", err)
	}
	for key := range pluginreview.SeverityCost {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("missing %s: %v", key, err)
		}
	}
}

func TestDesignAttestationService_BlankSeverityRefused(t *testing.T) {
	for _, verdict := range []string{model.DesignAttestationApproved, model.DesignAttestationNeedsRevision} {
		for _, raw := range []string{"", " \t\n "} {
			t.Run(verdict+"/"+raw, func(t *testing.T) {
				svc, store, task, design, c := attestationFixture(t, model.TaskStatusDesignReady)
				c.Verdict = verdict
				c.Findings = []pluginreview.Finding{{Message: "ok", Severity: "HIGH"}, {Message: "blank severity", Severity: raw}}
				beforeTask := b4ServiceGet(t, store, task.ID)
				beforeHistory := b4ServiceHistory(t, store, task.ID)
				result, err := svc.Attest(t.Context(), c)
				if result != nil {
					t.Fatalf("blank severity produced a result: %+v", result)
				}
				requireAttestationRule(t, err, "findings_invalid")
				if !errors.Is(err, model.ErrInvalid) || !errors.Is(err, errInvalidFindingSeverity) {
					t.Fatalf("blank severity was not an invalid finding severity: %v", err)
				}
				if !strings.Contains(err.Error(), "finding 1 has invalid severity") {
					t.Fatalf("diagnostic did not name finding index: %v", err)
				}
				for _, severity := range pluginreview.OrderedSeverities {
					if !strings.Contains(err.Error(), severity) {
						t.Errorf("diagnostic missing accepted severity %s: %v", severity, err)
					}
				}
				if _, err := store.GetLatestDesignAttestation(t.Context(), design.ID); !errors.Is(err, model.ErrNotFound) {
					t.Fatalf("blank severity wrote attestation: %v", err)
				}
				b4ServiceSame(t, beforeTask, b4ServiceGet(t, store, task.ID))
				if !reflect.DeepEqual(beforeHistory, b4ServiceHistory(t, store, task.ID)) {
					t.Fatal("blank severity wrote task history")
				}
				after, err := store.GetDesign(t.Context(), design.ID)
				if err != nil || !reflect.DeepEqual(after, design) {
					t.Fatalf("blank severity changed design: %+v %v", after, err)
				}
			})
		}
	}
}
