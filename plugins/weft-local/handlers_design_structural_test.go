package weftlocal

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDesignReviewStructuralContractAndUnchangedRecords(t *testing.T) {
	for _, state := range []model.TaskStatus{model.TaskStatusClaimed, model.TaskStatusDesignReady} {
		for _, kind := range []string{"pass", "revision"} {
			t.Run(string(state)+"/"+kind, func(t *testing.T) {
				p := testPlugin(t)
				ctx := context.Background()
				id := createTaskForDesignReviewFindings(t, p, ctx)
				content := incompleteDesignReviewContent()
				if kind == "pass" {
					content = approvedDesignReviewContent(t)
				}
				if _, err := p.services.entity.Tasks.Claim(ctx, id, "fixture-author"); err != nil {
					t.Fatal(err)
				}
				d := seedDesignForReviewFindings(t, p, ctx, id, content)
				store := p.services.workflow.Designs.ReviewResultStore().(storage.Store)
				if state == model.TaskStatusDesignReady {
					if err := p.services.workflow.Designs.TransitionTaskPath(ctx, id, "review fixture", string(state)); err != nil {
						t.Fatal(err)
					}
				}

				before, err := store.GetTask(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				designBefore, err := store.GetDesign(ctx, d.ID)
				if err != nil {
					t.Fatal(err)
				}
				history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
				if err != nil {
					t.Fatal(err)
				}
				raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, map[string]any{"action": "review", "task_id": id, "async": true}))
				if err != nil {
					t.Fatal(err)
				}
				var response map[string]any
				if err = json.Unmarshal(raw, &response); err != nil {
					t.Fatal(err)
				}
				if v, ok := response["status_transition"]; !ok || v != nil {
					t.Fatalf("expected explicit null status_transition: %s", raw)
				}
				if response["review_scope"] != "structural" || response["review_method"] != "rule_based" || response["content_evaluated"] != false || response["approval_required"] != true {
					t.Fatalf("wrong structural contract: %s", raw)
				}
				if _, ok := response["score"]; ok {
					t.Fatalf("content score present: %s", raw)
				}
				if want := []any{"StructuralGate", "SecurityHeuristicGate", "KBConstraintGate"}; !reflect.DeepEqual(response["checks_run"], want) {
					t.Fatalf("unexpected checks: %s", raw)
				}
				after, err := store.GetTask(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if before.Status != after.Status {
					t.Fatalf("designs.review changed task status: before=%s after=%s", before.Status, after.Status)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("review changed task record")
				}
				designAfter, err := store.GetDesign(ctx, d.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(designBefore, designAfter) {
					t.Fatal("review changed design record")
				}
				afterHistory, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(history, afterHistory) {
					t.Fatal("review changed task history")
				}
			})
		}
	}
}
