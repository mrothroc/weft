//go:build unix

package adhoctest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

const recoveryWorkflow = `process: {name: opaque-baseline}
initial: needs_design
states:
 - name: needs_design
   executor_action: design
   execution: {session_affinity: needs_design}
   outputs: [{name: plan, path: .weft/artifacts/plan.md}]
   artifact_hook: {version: 1, handler: store}
 - name: design_ready
   executor_action: design_review
   execution: {independent_of: needs_design}
   outputs: [{name: verdict, path: .weft/artifacts/verdict.md}]
   artifact_hook: {version: 1, handler: attest, params: {execution.source_stage: needs_design, execution.requires_capability: review}}
 - name: implement_design
   executor_action: implement
   execution: {session_affinity: needs_design}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: needs_design, to: [design_ready]}
 - {from: design_ready, to: [implement_design]}
 - {from: implement_design, to: [done]}
gate_bindings:
 - {transition: {from: implement_design, to: done}, gate: baseline_alpha, auto: true}
gates: {baseline_alpha: {}}
`

type reviewPrompts struct{ worker.PromptContextExtractor }

func (reviewPrompts) ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"daemon": {"execution:artifact-hooks-v1", "review"}}, func(context.Context) error { return nil }, nil
}

const ReviewEngine = `#!/bin/sh
set -e
n=0
if test -f "$0.count"; then n=$(cat "$0.count"); fi
n=$((n+1))
echo "$n" > "$0.count"
cat > "$0.$n.prompt"
id=session-$n
case "$n" in
1) echo stored-plan > .weft/artifacts/plan.md ;;
2) echo crash >&2; exit 17 ;;
3) grep -q stored-plan "$0.3.prompt" || exit 18
   echo crash >&2; exit 17 ;;
*) exit 19 ;;
esac
printf '{"type":"thread.started","thread_id":"%s"}\n' "$id"
echo '{"type":"item.completed","item":{"type":"agent_message","text":"done"}}'
echo '{"type":"turn.completed"}'
`

// ReviewRecovery exercises host execution and the signed effects protocol.
// The real provider's independently attested workflow is covered in pluginserver.
type ReviewRecovery struct {
	Deps  dispatch.Deps
	Crash *daemonproto.StageRecovery
	Body  []byte
}

func NewReviewRecovery(t *testing.T, bin string) *ReviewRecovery {
	fixture := &ReviewRecovery{}
	gates := &BaselineGates{}
	deps, _, policy := Ranged(t, recoveryWorkflow, gates)
	if err := os.WriteFile(filepath.Join(deps.ProjectRoot, ".gitignore"), []byte(".weft/artifacts/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	Git(t, deps.ProjectRoot, "add", ".gitignore")
	Git(t, deps.ProjectRoot, "commit", "-qm", "ignore declared artifacts")

	reg := iexecutor.NewExecutorRegistry()
	builtins.Register(reg, builtins.Options{Surface: builtins.SurfaceWorker, Verbosity: executor.VerbosityQuiet, LookPath: func(string) (string, error) { return bin, nil }})
	if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "base-model", MaxConcurrent: 1, EnvAllowlist: []string{"PATH", "TMPDIR"}}}); err != nil {
		t.Fatal(err)
	}
	deps.Registry = reg
	deps.BootConfig.ExecutorDefaults = reg.ExecutionDefaults()
	a := deps.Adhoc
	a.EngineFactory = runcomposition.EngineFactoryFromRegistry(reg)
	a.ClaimReporting = true
	a.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	a.Capabilities = runcomposition.Capabilities{Gates: gates, Prompts: reviewPrompts{worker.DefaultPromptContextExtractor()}, ArtifactContract: func(context.Context) error { return nil }}
	scope := daemonproto.AdhocAttachmentScope{Audience: "fixture-owner", ProviderNamespace: "namespace", StoreID: "fixture-store", ProviderPartition: "partition", SourceRoot: policy.Root}
	var published executor.ArtifactAck
	policy.Driver = adhocpolicy.New(scope, func(ctx context.Context, p daemonproto.AdhocEffectParams) (string, error) {
		op := p.Operation
		switch op.Kind {
		case "reserve":
			return "reserved", nil
		case "release":
			return "closed", nil
		case "fail":
			cmd, err := daemonproto.DecodeAdhocOperationCommand(op)
			if err != nil {
				return "", err
			}
			if cmd.Crash != nil {
				fixture.Crash = &daemonproto.StageRecovery{Scope: op.Scope, Updated: time.Now(), Crash: *cmd.Crash, Publication: published, FailureID: op.OperationID}
			}
			return "closing", nil
		case "complete", "escalate":
			return "closing", nil
		}
		return "active", nil
	})
	deps.WorkflowStartStateResolver = StartResolver(func(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
		v := dispatch.WorkflowStartStateAnswer{EntryChecked: true, RecoveryEnabled: true, StartState: "needs_design", Recovery: fixture.Crash, ProcessName: "opaque-baseline", Source: "status_match"}
		if fixture.Crash != nil {
			v.StartState = "design_ready"
			v.Source = "provider_resume"
		}
		return v, nil
	})
	policy.Driver.Artifact = func(p daemonproto.AdhocEffectParams, r *daemonproto.AdhocEffectReceipt) error {
		c, err := daemonproto.DecodeAdhocOperationCommand(p.Operation)
		if err != nil {
			return err
		}
		req := c.Artifact
		ack := &executor.ArtifactAck{Version: 1, Phase: req.Phase, Binding: req.Binding, InputDigest: req.InputDigest, OperationKey: req.OperationKey}
		r.Artifact = ack
		if req.Phase == "prepare" && req.Binding.Stage == "needs_design" {
			return nil
		}
		ack.StoredRef, ack.Revision = "doc", "v1"
		switch req.Phase {
		case "read":
			ack.Receipt = "receipt"
			ack.Files = []executor.ArtifactFile{{Name: "stored", Content: fixture.Body, Digest: fmt.Sprintf("%x", sha256.Sum256(fixture.Body))}}
		case "publish":
			ack.LifecycleAcknowledged, ack.LifecycleSatisfied = true, true
			if req.Binding.Stage == "needs_design" {
				fixture.Body = req.Files[0].Content
				ack.Receipt, ack.Review = "receipt", "pending"
				published = *ack
			}
		}
		return nil
	}
	a.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodArtifactHookContract {
			return json.Marshal(daemonproto.ArtifactHookContract{Version: 1, Supported: true, Handlers: []string{"store", "attest"}, Extensions: daemonproto.ArtifactDistinctActorExtensions()})
		}
		return policy.Call(ctx, method, raw)
	}

	deps.BootConfig.DefaultExecutor = "native"
	fixture.Deps = deps
	return fixture
}
