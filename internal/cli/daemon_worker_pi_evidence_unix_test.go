//go:build darwin || linux

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/config"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
	"wefthq.dev/weft/internal/plugin"
)

const piReceiptWorkflow = `process: {name: pi-receipt}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [delivered]}
gates: {inspect: {}}
gate_bindings:
 - transition: {from: working, to: delivered}
   gate: inspect
`

const piNoChangeText = `<weft-no-change>
{"version":1,"reason":"Already correct","checks":[{"name":"inspect","result":"observed"}]}
</weft-no-change>`

type piReceiptGate struct{ noChange bool }

func (g piReceiptGate) RunGates(_ context.Context, _ []string, output gate.StageOutput) (*gate.RunResult, error) {
	data, ok := output.Data.(worker.WorkflowGateInput)
	want := "checked"
	if g.noChange {
		want = piNoChangeText
	}
	pass := ok && data.WorkspaceSnapshot != nil && !data.WorkspaceSnapshot.Dirty && data.Artifact == want
	return &gate.RunResult{Accepted: pass, Results: []gate.GateResult{{GateName: "inspect", Passed: pass, NoChangeValidated: pass && g.noChange}}}, nil
}

type piReceiptFrame struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// TestPiWorkerExecutionEvidenceFixture exports actual host terminal frames. The
// opt-in directory is outside the checkout. Only volatile paths, worktree IDs
// duration and separately validated invocation UUIDs are normalized.
func TestPiWorkerExecutionEvidenceFixture(t *testing.T) {
	output := piReceiptOutputDirectory(t, os.Getenv("WEFT_PI_RECEIPT_FIXTURE_DIR"))
	digests := make(map[string]string)
	for _, tc := range []struct {
		name, stream, failure string
		count                 uint32
		noChange, flat, stale bool
	}{
		{name: "retained", stream: executortest.PiSuccess("checked"), count: 1},
		{name: "flat", stream: executortest.PiSuccess("checked"), count: 1, flat: true},
		{name: "stale", stream: executortest.PiSuccess("checked"), stale: true},
		{name: "no-change", stream: executortest.PiSuccess(piNoChangeText), count: 1, noChange: true},
		{name: "auth", stream: executortest.PiHeader + executortest.PiMessage("error", "checked", "401: unauthorized") + executortest.PiSettled, failure: "provider_auth"},
		{name: "unavailable", stream: executortest.PiHeader + executortest.PiMessage("stop", "checked", ""), failure: "evidence_unavailable"},
		{name: "length", stream: executortest.PiHeader + executortest.PiMessage("length", "checked", "") + executortest.PiSettled, count: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_AUTHOR_NAME", "Fixture")
			t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
			t.Setenv("GIT_COMMITTER_NAME", "Fixture")
			t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
			t.Setenv("GIT_AUTHOR_DATE", "2000-01-01T00:00:00Z")
			t.Setenv("GIT_COMMITTER_DATE", "2000-01-01T00:00:00Z")
			piReceiptGit(t, root, "init", "-q", "--object-format=sha1", "-b", "main")
			piReceiptGit(t, root, "commit", "-q", "--allow-empty", "-m", "base")
			base := piReceiptGit(t, root, "rev-parse", "HEAD")
			binary := filepath.Join(t.TempDir(), "fake-pi")
			script := "#!/bin/sh\nset -eu\n"
			if !tc.noChange {
				script += "printf result > answer.txt\ngit add answer.txt\ngit commit -qm result\n"
			}
			executortest.WriteFakeEngine(t, binary, script+executortest.PiStreamScript(tc.stream))
			baseDir := filepath.Join(t.TempDir(), "worktrees")
			if err := os.Mkdir(baseDir, 0700); err != nil {
				t.Fatal(err)
			}
			provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: baseDir, SourceRoot: root})
			if err != nil {
				t.Fatal(err)
			}
			registry := iexecutor.NewExecutorRegistry()
			registry.RegisterAdapter("pi", pi.NewWorkerAdapterFactory(false, executor.VerbosityQuiet, nil))
			cfg := iexecutor.ExecutorConfig{Name: "fixture-pi", Adapter: "pi", BinaryPath: binary,
				// The fake commits with a fixed identity and date for reproducible receipts.
				EnvAllowlist: []string{"PATH", "TMPDIR", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
					"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_AUTHOR_DATE",
					"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_COMMITTER_DATE"},
			}
			if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{cfg}); err != nil {
				t.Fatal(err)
			}

			run := wireRun("fixture-lease")
			lease := executor.TaskLease{Run: run, TaskID: "item", ExecutionID: "fixture-execution", LeaseToken: run.Lease.Token, LeaseGeneration: run.Lease.Generation, LeaseTimeout: time.Minute,
				RequiredEngine: "fixture-pi", TaskSpec: []byte(`{"task":{"id":"item","description":"work"}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: piReceiptWorkflow}}
			if tc.flat {
				lease.Workflow = nil
			}
			now := time.Now().UTC()
			var frames []piReceiptFrame
			tr := &entryRefusalTransport{send: func(req *plugin.Request) (*plugin.Response, error) {
				switch req.Method {
				case daemonproto.MethodWorkerRenew:
					if tc.stale {
						return &plugin.Response{Error: daemonproto.Error(daemonproto.CodeLeaseExpired, "fixture grant expired")}, nil
					}
					data, err := json.Marshal(worker.LeaseRenewal{Lease: run.Lease, ServerTime: now, ExpiresAt: now.Add(time.Minute)})
					return &plugin.Response{Result: data}, err
				case daemonproto.MethodWorkerWorkflowState:
					var p daemonproto.WorkerWorkflowStateParams
					if err := json.Unmarshal(req.Params, &p); err != nil {
						return nil, err
					}
					data, err := json.Marshal(daemonproto.WorkflowStateResult{State: p.State})
					return &plugin.Response{Result: data}, err
				case daemonproto.MethodWorkerComplete, daemonproto.MethodWorkerFail:
					frames = append(frames, piReceiptFrame{req.Method, append(json.RawMessage(nil), req.Params...)})
				}
				return &plugin.Response{Result: json.RawMessage(`{}`)}, nil
			}}
			pm := plugin.NewPluginManager()
			t.Cleanup(func() { _ = pm.Close() })
			pm.InsertTestPlugin("fixture", &plugin.ManagedPlugin{
				Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true}})}},
				Transport:  tr, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true},
			})
			authority, source, _ := newPluginWorkerBackend(plugin.NewComponentRouter(pm))
			versions := workerCompletionEvidenceVersions(registry.List())
			if v := versions[lease.RequiredEngine]; len(versions) != 1 || len(v) != 1 || v[0] != executor.ExecutionEvidenceVersion {
				t.Fatalf("wrong worker capabilities: %v", versions)
			}
			engineFactory := buildEngineFactoryFromRegistry(registry)
			gateRunner := piReceiptGate{tc.noChange}
			runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: source, Provisioner: provisioner,
				EngineFactory: engineFactory, Gates: gateRunner,
				Workflow:                   worker.NewWorkflowRunner(source, engineFactory, provisioner, gateRunner),
				CompletionEvidenceVersions: versions})
			// Process identity is a fixture input, so the wire witness is
			// reproducible on hosts where a process census is unavailable.
			ctx := execproc.WithProcessIdentityProbe(t.Context(), dirtyResultProbe{})
			// Keep the exported commit hashes stable even with conflicting ambient inputs.
			const id = "Fixture <fixture@example.invalid>"
			if err := config.WriteKey(root, config.CommitIdentityKey, id); err != nil {
				t.Fatal(err)
			}
			ctx, err = workerCommitIdentityContext(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_AUTHOR_NAME", "Ambient Author")
			t.Setenv("GIT_COMMITTER_EMAIL", "ambient@example.invalid")
			observation, err := runner.RunOnce(ctx, worker.RunInput{Lease: lease, Authority: authority, RenewalCadence: 10 * time.Second, NextSequence: 1})
			if tc.stale {
				if !errors.Is(err, executor.ErrLeaseLost) && !errors.Is(err, executor.ErrLeaseExpired) || len(frames) != 0 || observation.Terminal.Attempted {
					t.Fatalf("stale grant reached terminal delivery: %+v, %v", observation.Terminal, err)
				}
				writePiReceipt(t, output, digests, tc.name, struct {
					Refused bool `json:"refused"`
				}{true})
				return
			}
			if len(frames) != 1 || !observation.Terminal.Confirmed {
				t.Fatalf("terminal frames=%d receipt=%+v err=%v", len(frames), observation.Terminal, err)
			}

			frame := frames[0]
			if tc.failure != "" {
				if frame.Method != daemonproto.MethodWorkerFail {
					t.Fatalf("failure %s reached %s", tc.failure, frame.Method)
				}
				params, decodeErr := daemonproto.DecodeWorkerFailParams(frame.Params)
				if decodeErr != nil || !strings.Contains(params.Reason, tc.failure) {
					t.Fatalf("expected typed failure %s: %s, %v", tc.failure, params.Reason, decodeErr)
				}
			} else {
				if err != nil || frame.Method != daemonproto.MethodWorkerComplete {
					t.Fatalf("expected Complete, got %s: %v", frame.Method, err)
				}
				params, decodeErr := daemonproto.DecodeWorkerCompleteParams(frame.Params)
				if decodeErr != nil {
					t.Fatal(decodeErr)
				}
				result := params.Result
				ref := result.WorkspaceResultRef
				if ref == nil || ref.BaseCommit != base || (ref.HeadCommit == base) != tc.noChange || result.NoChange != tc.noChange {
					t.Fatalf("wrong retained result: %+v no_change=%t", ref, result.NoChange)
				}
				if !tc.noChange {
					if got := piReceiptGit(t, root, "show", "-s", "--format=%an <%ae>%n%cn <%ce>", ref.HeadCommit); got != id+"\n"+id {
						t.Fatalf("pool author and committer: %q", got)
					}
				}
				evidence := result.ExecutionEvidence
				if evidence == nil || evidence.Engine != lease.RequiredEngine || evidence.RunID != run.RunID ||
					evidence.ExecutionID != lease.ExecutionID || evidence.LeaseGeneration != run.Lease.Generation || len(evidence.Invocations) != 1 {
					t.Fatalf("wrong evidence identity: %+v", evidence)
				}
				inv := evidence.Invocations[0]
				stage := "working"
				if tc.flat {
					stage = "execute"
				}
				id, idErr := uuid.Parse(inv.InvocationID)
				if inv.StageID != stage || idErr != nil || id.Version() != 4 || len(inv.InvocationID) != 36 || inv.SuccessfulCompletions == nil ||
					*inv.SuccessfulCompletions != tc.count || inv.FailureCode != "" {
					t.Fatalf("wrong invocation: %+v", inv)
				}
				params.Result.Duration = 0
				params.Result.ExecutionEvidence.Invocations[0].InvocationID = "00000000-0000-4000-8000-000000000001"
				ref.RepositoryCommonDir, ref.Branch = "/fixture/repository/.git", "refs/heads/weft/lease/fixture-worktree"
				frame.Params, err = json.Marshal(params)
				if err != nil {
					t.Fatal(err)
				}
			}
			writePiReceipt(t, output, digests, tc.name, frame)
		})
	}
	if output != "" && !t.Failed() {
		writePiReceipt(t, output, digests, "manifest", digests)
	}
}

func piReceiptOutputDirectory(t *testing.T, output string) string {
	t.Helper()
	if output == "" {
		return output
	}
	canonical, err := filepath.EvalSymlinks(output)
	if err != nil || !filepath.IsAbs(canonical) {
		t.Fatal("fixture output must be an existing absolute directory outside the checkout")
	}
	repository := piReceiptGit(t, ".", "rev-parse", "--show-toplevel")
	relative, err := filepath.Rel(repository, canonical)
	if err != nil || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		t.Fatal("fixture output must be outside the checkout")
	}
	return canonical
}

func writePiReceipt(t *testing.T, output string, digests map[string]string, name string, value any) {
	t.Helper()
	if output == "" {
		return
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	filename := name + ".json"
	tmp, err := os.CreateTemp(output, ".receipt-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The rename below normally consumes the temp file; only a leftover needs removal.
		if err := os.Remove(tmp.Name()); err != nil && !errors.Is(err, os.ErrNotExist) { // #nosec G703 -- temp file this test created inside the operator-chosen export directory.
			t.Error(err)
		}
	})
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(output, filename)); err != nil { // #nosec G703 -- operator-chosen export directory for the receipt fixture; filename is a fixed fixture name.
		t.Fatal(err)
	}
	digests[filename] = fmt.Sprintf("%x", sha256.Sum256(data))
}

func piReceiptGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
