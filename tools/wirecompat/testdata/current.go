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
	const name = "fixture"
	audit := executor.GateEvaluationRecord{
		SchemaVersion: 1, EvaluationID: "evaluation", TaskID: "task", GateName: name,
		FromState: "work", ToState: "done", Engine: "engine", Model: "model", Attempt: 1,
		ReviewedHead: strings.Repeat("a", 40),
	}
	audit.ApplyVerdict(&gate.RunResult{
		Accepted: true, Reason: "approved", Violations: []gate.Violation{},
		Results: []gate.GateResult{{Passed: true, GateName: name, Provider: "reviewer"}},
	})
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
