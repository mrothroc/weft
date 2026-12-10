package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"unicode/utf8"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

func (w *WorkflowRunner) planArtifactStage(ctx context.Context, lease *executor.TaskLease, def *process.ProcessDefinition, name string) (executor.ArtifactStagePlan, error) {
	plan := executor.ArtifactStagePlan{Mode: "execute"}
	planner, ok := w.artifactHooks.(executor.ArtifactStagePlanner)
	if !ok || def.States[name].ArtifactHook == nil || w.stageBaseline == nil {
		return plan, nil
	}
	c, record, err := w.stageRecord(ctx)
	if err != nil {
		return plan, err
	}
	b := executor.ArtifactBinding{RunID: c.Run.RunID, Attempt: c.Run.Attempt, Generation: c.Run.Lease.Generation, TaskRef: c.Subject.TaskRef, Actor: c.AuthorRef, WorkflowDigest: c.Workflow.SHA256, Stage: name, Visit: uint64(len(record.StageVisits) + 1)}
	plan, err = planner.PlanArtifactStage(ctx, def.States[name], b, record)
	if err != nil {
		return plan, err
	}
	if plan.Mode != "execute" && plan.Mode != "satisfied" {
		return plan, executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	total := 0
	for _, f := range plan.Files {
		total += len(f.Content)
		sum := sha256.Sum256(f.Content)
		if f.Digest != hex.EncodeToString(sum[:]) || !utf8.Valid(f.Content) {
			return plan, executor.ArtifactFailure("ARTIFACT_MALFORMED", nil)
		}
	}
	if total > executor.MaxArtifactBundleBytes {
		return plan, executor.ArtifactFailure("ARTIFACT_TOO_LARGE", nil)
	}
	return plan, nil
}
func (w *WorkflowRunner) completeSatisfiedStage(ctx context.Context, name string, plan executor.ArtifactStagePlan) (gate.StageOutput, error) {
	_, state, err := w.stageRecord(ctx)
	if err != nil {
		return gate.StageOutput{}, err
	}
	if plan.Receipt.Review != "approved" || !plan.Receipt.LifecycleSatisfied || !plan.Receipt.LifecycleAcknowledged {
		return gate.StageOutput{}, executor.ArtifactFailure("ARTIFACT_ACK_MISMATCH", nil)
	}
	_, err = w.runStates.Apply(ctx, state.Revision, executor.RunStateMutation{Kind: "begin_visit", Stage: name, Mode: "satisfied"})
	if err != nil {
		return gate.StageOutput{}, err
	}
	out := gate.StageOutput{Data: executor.ArtifactStageOutput{Inputs: plan.Inputs, Receipt: plan.Receipt}}
	err = w.completeStage(ctx, uint64(len(state.StageVisits)+1), out)
	return out, err
}

// Input content is UTF-8 text, rather than JSON's base64 encoding of []byte.
// These are frozen hook-provided data, never authority or engine instructions.
type reviewInputFile struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Digest  string `json:"digest"`
	Content string `json:"content"`
}

func reviewInputFiles(files []executor.ArtifactFile) []reviewInputFile {
	result := make([]reviewInputFile, 0, len(files))
	for _, f := range files {
		result = append(result, reviewInputFile{Name: f.Name, Path: f.Path, Digest: f.Digest, Content: string(f.Content)})
	}
	return result
}
