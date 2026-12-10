package weftlocal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// stripQuotedIDs removes backslashes and double quotes so a message built with
// %q — reviewer "x" matches recorded design author — can be compared against the
// skill's teaching, which names the identity in prose rather than quoting an
// example id.
func stripQuotedIDs(s string) string {
	return strings.NewReplacer("\\\"", "", "\"", "").Replace(s)
}

// collapseWhitespace folds every whitespace run to a single space so a doc's
// hard line wrap ("matches\n  task claimant") still matches the unwrapped
// message the code emits.
func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// refusalArm is one out-of-sequence attestation, driven through the real handler
// and service so the rule and message asserted against the docs are the ones the
// code actually emits.
type refusalArm struct {
	name     string
	rule     string
	recovery string // the step the skill must give a reader who hits this refusal
	err      error
}

// refusalFixture builds a claimed task whose design has a distinct author and
// claimant, then records a passing structural receipt, so each arm only has to
// choose the one thing it breaks.
func refusalFixture(t *testing.T, ctx context.Context) (*Plugin, *sqlite.SQLiteStore, *model.Design, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	store, err := sqlite.New(root+"/sdlc.db", root, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := New("", WithStore(store), WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	taskID := createTaskForDesignReviewFindings(t, p, ctx)
	if _, err := p.services.entity.Tasks.TransitionTask(ctx, taskID, service.TaskTransitionCommand{Status: model.TaskStatusClaimed, ClaimedBy: "claimant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateStatusTransition(ctx, model.CreateStatusTransition{TaskID: taskID, FromStatus: "todo", ToStatus: "needs_design", ChangedBy: "author"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, testfixture.DesignInput(map[string]any{"action": "store", "task_id": taskID, "agent_id": "author"}, approvedDesignReviewContent(t)))); err != nil {
		t.Fatal(err)
	}
	design, err := store.GetDesignByTaskID(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if design.Author == "claimant" {
		t.Fatal("fixture must keep author and claimant distinct")
	}
	receipt, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, &pluginreview.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: pluginreview.StructuralPreconditionPassed, ChecksRun: []string{pluginreview.KBConstraintCheckName}, CheckResults: []pluginreview.StructuralCheck{{Name: pluginreview.KBConstraintCheckName, Completed: true}}, Findings: []pluginreview.Finding{}})
	if err != nil {
		t.Fatal(err)
	}
	return p, store, design, receipt.ID
}

func refusalArms(t *testing.T) []refusalArm {
	t.Helper()
	ctx := context.Background()
	arm := func(name, rule, recovery string, mutate func(p *Plugin, store *sqlite.SQLiteStore, design *model.Design, base map[string]any)) refusalArm {
		p, store, design, receipt := refusalFixture(t, ctx)
		base := map[string]any{"action": "attest", "task_id": design.TaskID, "structural_review_id": receipt, "reviewer_id": "independent", "reviewer_kind": "agent", "verdict": "APPROVED"}
		if mutate != nil {
			mutate(p, store, design, base)
		}
		_, err := p.HandleRequest(ctx, "designs", mustMarshal(t, base))
		return refusalArm{name: name, rule: rule, recovery: recovery, err: err}
	}

	return []refusalArm{
		arm("self_review", "reviewer_not_design_author", "reviewer identity distinct from the design's author", func(_ *Plugin, _ *sqlite.SQLiteStore, _ *model.Design, base map[string]any) {
			base["reviewer_id"] = "author"
			base["reviewer_kind"] = "human"
		}),
		arm("current_claimant", "reviewer_not_task_claimant", "reviewer identity distinct from the task's current claimant", func(_ *Plugin, _ *sqlite.SQLiteStore, _ *model.Design, base map[string]any) {
			base["reviewer_id"] = "claimant"
		}),
		arm("source_state", "attestation_source_state", "put the task back into the design phase", func(p *Plugin, _ *sqlite.SQLiteStore, design *model.Design, _ map[string]any) {
			if _, err := p.services.entity.Tasks.TransitionTask(ctx, design.TaskID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, Force: true, ClaimedBy: "claimant"}); err != nil {
				t.Fatal(err)
			}
		}),
		arm("immutable", "approved_revision_immutable", "revise the design and re-review", func(p *Plugin, _ *sqlite.SQLiteStore, _ *model.Design, base map[string]any) {
			if _, err := p.HandleRequest(ctx, "designs", mustMarshal(t, base)); err != nil {
				t.Fatalf("first approval: %v", err)
			}
			base["reviewer_id"] = "someone-else"
		}),
		arm("revision_mismatch", "design_revision_mismatch", "run `designs action=review` again", func(_ *Plugin, store *sqlite.SQLiteStore, design *model.Design, _ map[string]any) {
			content := design.Content + " revised"
			if _, err := store.UpdateDesign(ctx, design.ID, model.UpdateDesign{Content: &content}); err != nil {
				t.Fatal(err)
			}
		}),
		arm("latest_failed", "structural_precondition_required", "attest against the receipt it returns", func(_ *Plugin, store *sqlite.SQLiteStore, design *model.Design, _ map[string]any) {
			// A newer passing receipt exists, so the named passing receipt is no
			// longer the latest structural attempt.
			if _, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, &pluginreview.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: pluginreview.StructuralPreconditionPassed, ChecksRun: []string{pluginreview.KBConstraintCheckName}, CheckResults: []pluginreview.StructuralCheck{{Name: pluginreview.KBConstraintCheckName, Completed: true}}, Findings: []pluginreview.Finding{}}); err != nil {
				t.Fatal(err)
			}
		}),
	}
}

// TestDesignAttestRefusalMessagesMatchSkill drives each out-of-sequence refusal
// through the real handler and service and asserts the skill teaches the message
// the code actually emits. A message change in the code fails this test, which
// keeps the recovery guidance a reader follows from drifting away from the
// refusal they see.
func TestDesignAttestRefusalMessagesMatchSkill(t *testing.T) {
	body, err := SkillsFS.ReadFile("skills/sdlc.md")
	if err != nil {
		t.Fatal(err)
	}
	skill := string(body)
	// Compare case-insensitively with whitespace folded: the doc's prose capitalises
	// a sentence start and hard-wraps long lines, while the code's messages are
	// single lowercase sentences.
	normalized := collapseWhitespace(strings.ToLower(stripQuotedIDs(skill)))

	for _, a := range refusalArms(t) {
		t.Run(a.name, func(t *testing.T) {
			if a.rule == "" {
				t.Fatalf("arm %q declares no rule: %v", a.name, a.err)
			}
			var protocol *ProtocolError
			if !errors.As(a.err, &protocol) {
				t.Fatalf("expected a protocol refusal %s, got %v", a.rule, a.err)
			}
			if got, _ := protocol.Details["rule"].(string); got != a.rule {
				t.Fatalf("want rule %q, got %q (%s)", a.rule, got, protocol.Message)
			}
			if !strings.Contains(skill, a.rule) {
				t.Errorf("skill does not document rule %q", a.rule)
			} // protocol.Message is "<rule>: <the service's message>". A message built
			// with %q embeds an example id (reviewer "author" matches ...), which no
			// doc can reproduce, so only the static text after the quoted id is
			// compared.
			raw := strings.TrimPrefix(protocol.Message, a.rule+": ")
			if idx := strings.LastIndex(raw, "\""); idx >= 0 {
				raw = raw[idx+1:]
			}
			message := collapseWhitespace(strings.ToLower(strings.TrimSuffix(strings.TrimSpace(stripQuotedIDs(raw)), ".")))
			if message == "" {
				t.Fatalf("message %q lost all content after normalizing", protocol.Message)
			}
			if !strings.Contains(normalized, message) {
				t.Errorf("skill does not carry the message the code emits for rule %q: %q", a.rule, protocol.Message)
			}
			if !strings.Contains(normalized, collapseWhitespace(strings.ToLower(a.recovery))) {
				t.Errorf("skill documents rule %q without its recovery step %q", a.rule, a.recovery)
			}
		})
	}
}
