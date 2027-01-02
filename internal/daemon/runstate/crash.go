package runstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
)

// ImportCrash initializes a successor after the provider consumed its one-use
// recovery. Require the verified author record for reviewer independence.
func (w *Writer) ImportCrash(ctx context.Context, r daemonproto.StageRecovery, hook process.ArtifactHook) error {
	a := r.Publication
	c := w.context
	b := a.Binding
	if b.RunID != c.Run.PredecessorRunID || b.Actor != c.AuthorRef || b.TaskRef != c.Subject.TaskRef || b.WorkflowDigest != c.Workflow.SHA256 || c.Run.Placement != "adhoc" || b.RunID == c.Run.RunID {
		return executor.ErrContinuityBindingMismatch
	}
	raw, err := json.Marshal(struct{ Data executor.ArtifactStageOutput }{executor.ArtifactStageOutput{Receipt: a, Hook: hook}})
	if err != nil {
		return err
	}
	digest := executor.ArtifactDigest(r)
	product := executor.RunStateArtifact{Content: string(raw), Digest: executor.ArtifactDigest(json.RawMessage(raw))}
	product.Reference = "inline:sha256:" + product.Digest
	recovery := &executor.RecoveredStage{Stage: r.Crash.Stage, StoredRef: a.StoredRef, Revision: a.Revision}
	target := executor.RunState{
		SchemaVersion: 1, Revision: 1, RunID: c.Run.RunID, Context: c, EngineProvenance: w.engineProvenance,
		ImportedFrom: b.RunID, ImportedRevision: r.Crash.Revision, ImportDigest: digest,
		StageVisits: []executor.RunStateVisit{}, AffinitySessions: map[string]executor.AffinitySession{}, Recovery: recovery,
		ImportedOutputs: []executor.ImportedOutput{{SourceRunID: b.RunID, State: b.Stage, Visit: b.Visit, Artifact: product}},
	}
	return w.mutate(ctx, digest, func(conn *sql.Conn) error {
		if existing, e := load(ctx, conn, target.RunID); e == nil {
			if existing.ImportDigest != digest || existing.Recovery == nil || existing.Revision != 1 || !sameSubject(existing.Context, c) || existing.Context.ExecutionID != c.ExecutionID {
				return ErrConflict
			}
			return nil
		} else if !errors.Is(e, ErrNotFound) {
			return e
		}
		source, e := load(ctx, conn, b.RunID)
		if e != nil {
			return e
		}
		if !sameSubject(source.Context, c) || source.ReservedFor != "" || !matchingCrash(source, r) {
			return executor.ErrContinuityBindingMismatch
		}
		target.AffinitySessions[b.Stage] = source.AffinitySessions[b.Stage]
		return save(ctx, conn, target, 0, true)
	})
}

func matchingCrash(source executor.RunState, r daemonproto.StageRecovery) bool {
	actual := daemonproto.CrashEvidence(source)
	b := r.Publication.Binding
	if actual == nil || *actual != r.Crash || b.Visit == 0 || b.Visit > uint64(len(source.StageVisits)) || b.Visit >= actual.Visit {
		return false
	}
	v := source.StageVisits[b.Visit-1]
	var output struct{ Data executor.ArtifactStageOutput }
	return v.Status == "complete" && v.Number == b.Visit && v.Attempt == b.Attempt && v.Generation == b.Generation &&
		v.ExecutionID == source.Context.ExecutionID && v.Output.Digest == executor.ArtifactDigest(json.RawMessage(v.Output.Content)) &&
		v.Stage == b.Stage && v.ActorRef == b.Actor && v.Session == source.AffinitySessions[b.Stage] &&
		json.Unmarshal([]byte(v.Output.Content), &output) == nil && executor.ArtifactDigest(output.Data.Receipt) == executor.ArtifactDigest(r.Publication)
}
