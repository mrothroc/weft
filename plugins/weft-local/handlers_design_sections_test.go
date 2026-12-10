package weftlocal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

// designSectionInput is the six-section payload a caller supplies when they use
// the parameters the schema advertises. Values are distinguishable so an
// assertion can prove each one reached the stored content.
func designSectionInput() map[string]any {
	return map[string]any{
		"problem_analysis":    "PA-body",
		"proposed_solution":   "PS-body",
		"technical_decisions": "TD-body",
		"implementation_plan": "IP-body",
		"testing_strategy":    "TS-body",
		"risk_assessment":     "RA-body",
	}
}

func designRequest(t *testing.T, p *Plugin, ctx context.Context, params map[string]any) (map[string]any, error) {
	t.Helper()
	raw, err := p.HandleRequest(ctx, "designs", mustMarshal(t, params))
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal designs response: %v", err)
	}
	return out, nil
}

// TestDesignSectionsAreHonouredNotJustReceived is the regression for the
// design-sections defect on create AND store. Both actions advertise the six
// sections (schema oneOf/3 and oneOf/4); before the fix both discarded all six
// and failed with "content is required".
//
// It asserts the sections reach the STORED CONTENT, not merely that the call
// succeeded — a handler that accepted the fields and dropped them would still
// return success, which is the exact defect in a new hat.
func TestDesignSectionsAreHonouredNotJustReceived(t *testing.T) {
	for _, action := range []string{"create", "store"} {
		t.Run(action, func(t *testing.T) {
			p := testPlugin(t)
			ctx := context.Background()
			task := createTaskForDesignAuthorTest(t, p, ctx, "section-claimant")

			params := designSectionInput()
			params["action"] = action
			params["task_id"] = task.ID

			resp, err := designRequest(t, p, ctx, params)
			if err != nil {
				t.Fatalf("designs %s with six sections: %v", action, err)
			}

			content, _ := resp["content"].(string)
			for key, want := range map[string]string{
				"problem_analysis":    "PA-body",
				"proposed_solution":   "PS-body",
				"technical_decisions": "TD-body",
				"implementation_plan": "IP-body",
				"testing_strategy":    "TS-body",
				"risk_assessment":     "RA-body",
			} {
				if !strings.Contains(content, "<"+key+">") {
					t.Errorf("stored content is missing the <%s> envelope: %q", key, content)
				}
				if !strings.Contains(content, want) {
					t.Errorf("stored content lost the %s body %q: %q", key, want, content)
				}
			}

			// AC5: authorship must survive the refactor on the SECTION path.
			// The claimant is resolved before the create transition clears the
			// claim; no existing test covered this path because it did not exist.
			if got := resp["author"]; got != "section-claimant" {
				t.Errorf("author = %v, want section-claimant (resolved from the task claimant)", got)
			}
		})
	}
}

// TestDesignSectionsWorkOnUpdate covers schema oneOf/5. Landing create and
// leaving update advertising a dead parameter would have moved the defect
// rather than closing it, so update gets its own regression.
func TestDesignSectionsWorkOnUpdate(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	task := createTaskForDesignAuthorTest(t, p, ctx, "section-claimant")

	created, err := designRequest(t, p, ctx, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, designAuthorTestContent))
	if err != nil {
		t.Fatalf("seed design: %v", err)
	}
	designID, _ := created["id"].(string)
	if designID == "" {
		t.Fatalf("seed design has no id: %v", created)
	}

	params := designSectionInput()
	params["problem_analysis"] = "UPDATED-PA"
	params["action"] = "update"
	params["design_id"] = designID

	resp, err := designRequest(t, p, ctx, params)
	if err != nil {
		t.Fatalf("designs update with six sections: %v", err)
	}
	content, _ := resp["content"].(string)
	if !strings.Contains(content, "UPDATED-PA") {
		t.Errorf("update did not apply the section content: %q", content)
	}
	if !strings.Contains(content, "<risk_assessment>") {
		t.Errorf("update lost a section envelope: %q", content)
	}
}

func TestDesignLegacyContentRefused(t *testing.T) {
	for _, action := range []string{"create", "store", "update"} {
		t.Run(action, func(t *testing.T) {
			p := testPlugin(t)
			ctx := context.Background()
			task := createTaskForDesignAuthorTest(t, p, ctx, "retired-claimant")

			params := designSectionInput()
			params["action"] = action
			params["content"] = designAuthorTestContent
			params["task_id"] = task.ID
			if action == "update" {
				delete(params, "task_id")
				seeded, err := designRequest(t, p, ctx, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, designAuthorTestContent))
				if err != nil {
					t.Fatalf("seed design: %v", err)
				}
				params["design_id"], _ = seeded["id"].(string)
			}

			_, err := designRequest(t, p, ctx, params)
			if err == nil {
				t.Fatalf("designs %s accepted both content and sections; want a refusal", action)
			}
			if !strings.Contains(err.Error(), "parameter \"content\"") {
				t.Errorf("expected retired content to be named in error %q", err)
			}
		})
	}
}

// TestDesignEmptySectionsErrorNamesWhatWasExpected is AC7. The old message for
// this state was "content is required" — told to a caller who had just supplied
// content. The replacement must name the sections that were expected.
func TestDesignEmptySectionsErrorNamesWhatWasExpected(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	task := createTaskForDesignAuthorTest(t, p, ctx, "empty-claimant")

	_, err := designRequest(t, p, ctx, map[string]any{
		"action": "store", "task_id": task.ID,
	})
	if err == nil {
		t.Fatal("designs store with no content and no sections succeeded; want a refusal")
	}
	msg := err.Error()
	for _, want := range []string{"problem_analysis", "risk_assessment"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name the expected section %q", msg, want)
		}
	}
	if strings.TrimSpace(msg) == "content is required" {
		t.Errorf("error is still the bare misleading message: %q", msg)
	}
}

// TestDesignDuplicateTaskStillReportsConflict pins the error-CLASS translation
// across the shared-handler routing, not just the happy path.
//
// The adapter converts internal/model sentinels into the shared package's own
// sentinels (sharedadapter.WrapModelErr wraps only the shared sentinel and
// flattens the original to a string). So after routing create/store through the
// shared handler, errors.Is(err, model.ErrConflict) is false by the time the
// error reaches the handler, and the plugin's mapError falls through to
// INTERNAL: a duplicate design reported "internal error processing design"
// instead of a conflict.
//
// That regression was caught only by the ~8-minute e2e CLI suite. This is the
// unit-level guard so the next person finds it in seconds.
func TestDesignDuplicateTaskStillReportsConflict(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	task := createTaskForDesignAuthorTest(t, p, ctx, "dup-claimant")

	if _, err := designRequest(t, p, ctx, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, designAuthorTestContent)); err != nil {
		t.Fatalf("seed design: %v", err)
	}

	_, err := designRequest(t, p, ctx, testfixture.DesignInput(map[string]any{"action": "store", "task_id": task.ID}, designAuthorTestContent))
	if err == nil {
		t.Fatal("second design for the same task succeeded; want a conflict")
	}
	msg := err.Error()
	if !strings.Contains(msg, "CONFLICT") && !strings.Contains(msg, "conflict") {
		t.Errorf("duplicate design error %q is not reported as a conflict", msg)
	}
	if strings.Contains(msg, "INTERNAL") {
		t.Errorf("duplicate design was downgraded to an opaque internal error: %q", msg)
	}
}
