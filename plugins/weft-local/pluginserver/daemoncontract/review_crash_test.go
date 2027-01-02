package daemoncontract_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// Seed committed provider observations only. The dispatch test exercises issuance.
func seedReviewCrash(t *testing.T, h daemonStdioSession, id string) {
	t.Helper()
	ctx := t.Context()
	d, err := service.NewDesignService(h.store).Create(ctx, model.CreateDesign{TaskID: id, Content: workerAttestationContent, Author: "designer"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := h.store.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	structural, err := designgate.NewDesignReviewPipeline("local", service.NewKnowledgeService(h.store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(d.Content), TaskID: id, ProjectID: task.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := service.NewReviewResultService(h.store).RecordStructuralDesignReview(ctx, d, structural)
	if err != nil {
		t.Fatal(err)
	}
	r := daemonproto.AdhocEffectReceipt{IssuerID: "issuer", IssuerEpoch: "epoch"}
	r.ActorID = d.Author
	r.Run.RunID = "source"
	r.Run.Attempt = 1
	r.LeaseGeneration = "1"
	r.BindingID = "binding"
	r.Scope.TaskRef = id
	write := func(op, kind, phase string) {
		r.OperationID = op
		r.Kind = kind
		r.Phase = phase
		raw, e := json.Marshal(r)
		if e != nil {
			t.Fatal(e)
		}
		_, e = h.store.DB().Exec(`INSERT INTO adhoc_effect_consumptions(issuer_id,reference_id,operation_id,issuer_epoch,binding_id,effect_kind,effect_phase,claims_digest,request_digest,scope,outcome,receipt,committed_at) VALUES('issuer',?,?,'epoch','binding',?,?,'','','{}','receipt',?,'')`, op, op, kind, phase, raw)
		if e != nil {
			t.Fatal(e)
		}
	}
	r.Artifact = &executor.ArtifactAck{OperationKey: "publish", Binding: executor.ArtifactBinding{Stage: "needs_design", TaskRef: id, Visit: 1, Actor: d.Author, RunID: "source", Attempt: 1, Generation: "1"}, Phase: "publish", StoredRef: d.ID, Revision: designapproval.ArtifactRevision(d), Receipt: receipt.ID, Review: "pending", LifecycleAcknowledged: true, LifecycleSatisfied: true}
	write("publish", "artifact", "active")
	r.Artifact.Binding.Stage = "design_ready"
	r.Artifact.Binding.Visit = 2
	r.Artifact.Binding.Actor = "reviewer"
	r.Artifact.Phase = "prepare"
	write("prepare", "artifact", "active")
	r.Artifact = nil
	r.Crash = &daemonproto.StageCrash{PublicationKey: "publish", Anchor: "needs_design", Stage: "design_ready", Visit: 2}
	write("fail", "fail", "closing")
	r.Crash = nil
	r.ReleasedVersion = &task.UpdatedAt
	write("release", "release", "closed")
}
