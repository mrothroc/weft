// Run this file by name in the root workspace. Only JSON crosses into the
// standalone test, which links a different release of the same packages.
package main

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/result"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func marshal(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	must(err)
	return raw
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "stage-recovery" {
		cmd := daemonproto.TaskAdhocCommand{Message: "engine failed"}
		plain := marshal(cmd)
		cmd.Crash = &daemonproto.StageCrash{PublicationKey: "publication", Stage: "review", Anchor: "create", Visit: 2, Revision: 7, Engine: "native", SessionHash: strings.Repeat("a", 64), DescriptorHash: strings.Repeat("b", 64)}
		selected := marshal(cmd)
		op := daemonproto.AdhocEffectOperation{Command: selected}
		op.Kind = "fail"
		op.Run.Placement = "adhoc"
		_, err := daemonproto.DecodeAdhocOperationCommand(op)
		must(err)
		must(json.NewEncoder(os.Stdout).Encode(map[string]any{"plain": plain, "selected": selected}))
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "artifact" {
		artifactPeers()
		return
	}
	const name = "fixture"
	audit := executor.GateEvaluationRecord{
		SchemaVersion: executor.GateEvaluationSchemaVersion, EvaluationID: "evaluation", TaskID: "task", GateName: name,
		FromState: "work", ToState: "done", Engine: "engine", Model: "model", Attempt: 1,
		ReviewedHead: strings.Repeat("a", 40),
	}
	audit.ApplyVerdict(&gate.RunResult{
		Accepted: true, Reason: "approved", Violations: []gate.Violation{},
		Results: []gate.GateResult{{Passed: true, GateName: name, Provider: "reviewer"}},
	})
	profile := daemonproto.GateAuditFor(nil)
	if len(os.Args) == 2 && os.Args[1] == "effort" {
		audit.Effort = "high"
		if _, err := profile.Project(audit); err == nil {
			log.Fatal("undeclared peer accepted effort")
		}
		profile = daemonproto.GateAuditFor([]coreplugin.CapabilityDecl{{Name: daemonproto.CapabilityGateEvaluationV2}})
	}
	audit, err := profile.Project(audit)
	must(err)
	if audit.Effort == "" && audit.SchemaVersion != 1 {
		log.Fatal("legacy audit not projected")
	}
	command := marshal(daemonproto.TaskAdhocCommand{Gate: &audit})
	cmd, err := daemonproto.DecodeTaskAdhocCommand(command)
	must(err)

	if cmd.Gate == nil || cmd.Gate.Provider != "reviewer" {
		log.Fatal("missing ad hoc attribution")
	}
	checkAudit(*cmd.Gate)

	// The worker backend strips host-only provider attribution.
	audit.Provider = ""
	run := executor.RunBinding{RunID: "run", Attempt: 1, Placement: "pool", ProviderAdmissionKey: "key",
		DispatchedAt: time.Unix(100, 0).UTC(), Lease: executor.LeaseRef{Token: "fixture-token", Generation: "one"}}
	must(run.Validate())
	worker := marshal(host.WorkerGateEvaluationParams{
		WorkerExecutionBinding: daemonproto.WorkerExecutionBinding{
			RunContractVersion: daemonproto.WorkerBindingContractVersion(run), Run: &run, Lease: &run.Lease, ExecutionID: "execution"},
		Record: audit,
	})
	params, err := host.DecodeWorkerGateEvaluationParams(worker)
	must(err)

	checkAudit(params.Record)
	if len(os.Args) == 2 && os.Args[1] == "effort" {
		for _, r := range []executor.GateEvaluationRecord{*cmd.Gate, params.Record} {
			if r.Effort != "high" || r.SchemaVersion != 2 {
				log.Fatal("current decoder dropped effort")
			}
		}
		must(json.NewEncoder(os.Stdout).Encode(map[string]json.RawMessage{"TaskAdhocCommand": command, host.MethodWorkerGateEvaluation: worker}))
		return
	}
	if params.Record.Provider != "" || params.Run == nil || params.Lease == nil {
		log.Fatal("invalid worker fixture")
	}
	response := marshal(result.Result{Passed: true, GateName: name, Reason: "approved", Evidence: json.RawMessage(`{"checked":true}`)})
	_, err = plugin.DecodeGateResult(name, "review", response)
	must(err)
	manifest := marshal(coreplugin.PackageManifest{
		Name: "fixture", Version: "1.0.0", Transport: "stdio", EntryPoint: "fixture",
		Components: coreplugin.NewComponentMap(map[string]*coreplugin.Component{
			"daemon": {Enabled: true, Capabilities: []coreplugin.CapabilityDecl{
				{Name: daemonproto.CapabilityPoolAdmissionCheck, Category: "worker", Trust: "cloud"},
				{Name: daemonproto.CapabilityResolvePoolOptions, Category: "worker", Trust: "cloud", Label: "Resolve pool options"},
			}},
		}),
	})
	_, err = coreplugin.ParsePackageManifest(manifest)
	must(err)
	must(json.NewEncoder(os.Stdout).Encode(map[string]json.RawMessage{
		"plugin.json":      manifest,
		"TaskAdhocCommand": command, host.MethodWorkerGateEvaluation: worker, "result.Result": response,
	}))
}

func checkAudit(r executor.GateEvaluationRecord) {
	if !r.Passed || r.EvaluatedPass == nil || !*r.EvaluatedPass || r.Outcome != executor.GateEvaluationOutcomePassed || len(r.ReviewedHead) != 40 {
		log.Fatal("expected managed passing audit with reviewed_head")
	}
}

// Keep the selected command out of the cases promised to older readers.
// Only the misrouting control sends that command to the pinned decoder.
func artifactPeers() {
	now := time.Unix(100, 0).UTC()
	contract := daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"opaque"}, Extensions: []string{daemonproto.ArtifactEscalationExtension}}
	scope := daemonproto.AdhocAttachmentScope{Audience: "plugin", ProviderNamespace: "ns", StoreID: "store", ProviderPartition: "partition", SourceRoot: "/repo"}.Task("task", "life", "1")
	r := executor.ArtifactRequest{Version: 1, Phase: "publish", Hook: process.ArtifactHook{Version: 1, Handler: "opaque"}, Binding: executor.ArtifactBinding{Actor: "actor", TaskRef: "task", RunID: "run", Attempt: 1, Generation: "1", Stage: "work", Visit: 1, WorkflowDigest: "sha"}}
	executor.SealArtifactRequest(&r)
	cmd := daemonproto.TaskAdhocCommand{Artifact: &r}
	op := daemonproto.AdhocEffectOperation{Version: 2, Scope: scope, Command: marshal(cmd)}
	op.AdhocCorrelation = daemonproto.AdhocCorrelation{
		Run:         daemonproto.AdhocRunBinding{RunID: "run", Attempt: 1, DispatchedAt: now, Placement: "adhoc"},
		ExecutionID: "exec", LeaseFingerprint: strings.Repeat("a", 64), LeaseGeneration: "1",
		BindingID: "binding", ReservationID: "reservation", ActorID: "actor", OperationID: r.OperationKey, Kind: "artifact"}
	op.Mode, op.BindingPhase, op.BindingRevision = "active", "active", 1
	digest, err := daemonproto.AdhocOperationDigest(op)
	must(err)
	p := daemonproto.AdhocEffectParams{Operation: op}
	p.Reference.Claims = daemonproto.AdhocEffectClaims{Version: 1, IssuerID: "issuer", IssuerEpoch: "epoch", KeyID: "key", ReferenceID: strings.Repeat("A", 43), AdhocEffectScope: scope, AdhocEffectBinding: op.AdhocEffectBinding, RequestDigest: digest, IssuedAt: now, NotBefore: now, AdmitUntil: now.Add(time.Minute)}
	receipt, err := daemonproto.NewAdhocEffectReceipt(p, "refused", "review stopped")
	must(err)
	receipt.ArtifactReason = "ARTIFACT_HOOK_FAILED"
	result := daemonproto.AdhocEffectResult{Version: 2, Receipt: receipt}
	plain := marshal(result)
	_, err = daemonproto.DecodeAdhocEffectResult(plain, p)
	must(err)
	result.Receipt.Event = &executor.EscalationEvent{TaskID: "task", Reason: executor.EscalationReasonHumanReviewRequest, Question: "Proceed?", Options: []string{"Yes", "No"}, Metadata: map[string]string{"review_session_id": "review-42"}}
	cmd.ArtifactEscalationVersion = daemonproto.ArtifactEscalationVersion
	selected := marshal(cmd)
	_, err = daemonproto.DecodeTaskAdhocCommand(selected)
	must(err)
	must(json.NewEncoder(os.Stdout).Encode(map[string]any{"contract": contract, "request": p, "plain": plain, "question": result, "selected": selected}))
}
