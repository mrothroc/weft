//go:build unix

package poolexecution_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

type inputHydrator struct {
	f    *poolExecutionFixture
	body string
}

func (h inputHydrator) Hydrate(ctx context.Context, m map[string]any) (*iexecutor.Quest, error) {
	s := h.f.h.Store
	if h.body != "" {
		id := h.f.taskID
		d, err := s.CreateDesign(ctx, model.CreateDesign{TaskID: id, Author: "author", Content: h.body})
		if err != nil {
			return nil, err
		}
		receipt, err := service.NewReviewResultService(s).RecordStructuralDesignReview(ctx, d, &review.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: review.StructuralPreconditionPassed, ChecksRun: []string{review.KBConstraintCheckName}, CheckResults: []review.StructuralCheck{{Name: review.KBConstraintCheckName, Completed: true}}, Findings: []review.Finding{}})
		if err != nil {
			return nil, err
		}
		_, err = service.NewDesignAttestationService(s, h.f.h.TaskSvc).Attest(ctx, service.DesignAttestationCommand{TaskID: id, StructuralReviewID: receipt.ID, ReviewerID: "independent", ReviewerKind: "agent", Verdict: model.DesignAttestationApproved})
		if err != nil {
			return nil, err
		}
	}
	return runtimeexecutor.NewHydrator(s).Hydrate(ctx, m)
}

type poolInputEngine struct{ prompt string }

func (e *poolInputEngine) Execute(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	var q iexecutor.Quest
	if err := json.Unmarshal(l.TaskSpec, &q); err != nil {
		return gate.StageOutput{}, err
	}
	e.prompt = cliexec.BuildQuestPromptBody(&q)
	return gate.StageOutput{Data: "done"}, nil
}

func TestPoolFreshStageInput(t *testing.T) {
	const raw = `process: {name: pool-execution, version: "1"}
initial: in_progress
states:
 - name: needs_design
   executor_action: design
   outputs: [{name: output, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: design.store_review}
 - {name: in_progress, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: needs_design, to: [in_progress]}
 - {from: in_progress, to: [done, needs_design]}
`
	for _, tc := range []struct{ name, body string }{
		{"absent", ""}, {"approved", "approved pool text"}, {"oversized", strings.Repeat("x", executor.MaxArtifactBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			engine := new(poolInputEngine)
			f := &poolExecutionFixture{engine: engine, prompts: workflow.NewPromptContextExtractor()}
			if body != "" {
				f.taskStatus = "design_ready"
			}
			f.hydration = &dispatch.DispatchDeps{Hydrator: inputHydrator{f, body}}
			newPoolExecutionFixtureWith(t, f, raw, poolCodexEngines, poolCodexDefaults, nil)
			err := f.run(t)
			if len(body) > executor.MaxArtifactBytes {
				var failure *executor.ArtifactError
				if !errors.As(err, &failure) || failure.Reason != "ARTIFACT_TOO_LARGE" || engine.prompt != "" {
					t.Fatalf("oversize input reached engine or wrong error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err, f.source.failures)
			}
			prompt := engine.prompt
			if prompt == "" {
				t.Fatal("missing engine call")
			}
			if strings.Contains(prompt, "Design is complete and approved") != (body != "") || body != "" && strings.Count(prompt, body) != 1 {
				t.Fatalf("wrong stage prompt %q", prompt)
			}
		})
	}
}
