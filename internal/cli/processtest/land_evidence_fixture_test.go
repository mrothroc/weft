//go:build darwin || linux

package processtest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/landqueue/ingress"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const (
	landFixtureActor   = "fixture-implementer"
	landFixtureAttempt = 1
)

func (f *landFixture) recordEvidence() {
	f.t.Helper()
	ctx := f.t.Context()
	path := filepath.Join(f.root, storepaths.DirName, storepaths.DaemonDBFileName)
	journal := admissionstore.New(path)
	if err := journal.Initialize(ctx); err != nil {
		f.t.Fatal(err)
	}
	inputs := runtimepath.Inputs{Home: f.home, TempDir: f.dir}
	layout, err := inputs.Layout()
	if err != nil {
		f.t.Fatal(err)
	}
	cfg, err := journal.AdhocConfig(ctx, layout, inputs)
	if err != nil {
		f.t.Fatal(err)
	}
	host, err := adhoclease.Open(ctx, cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() {
		if err := host.Close(); err != nil {
			f.t.Error(err)
		}
	}()

	engine := filepath.Join(f.dir, "fixture-engine")
	// The fixture engine moves only its own managed checkout to the planned
	// result commit. It execs one Git process, with hooks and auto-maintenance disabled.
	executortest.WriteFakeEngine(f.t, engine, "#!/bin/sh\nexec git -c core.hooksPath=/dev/null -c maintenance.auto=false reset --hard \"$1\"\n")
	provider := f.startEvidenceProvider(host)
	projectID := f.createEvidenceRow(provider.transport, "projects", map[string]string{"name": "Landing fixture", "process_name": "fixture"})
	for i := range f.items {
		item := &f.items[i]
		taskID := f.createEvidenceRow(provider.transport, "tasks", map[string]string{"project_id": projectID, "title": item.Key})
		run := f.completeFixtureRun(journal, host, layout.Workspaces(), provider, engine, taskID, item)
		item.Run = &landqueue.RunReference{ID: run.RunID, Attempt: landFixtureAttempt}
		item.Source = daemonproto.GitLandSource{
			Repository: run.Ref.RepositoryCommonDir, Ref: run.Ref.Branch, BaseOID: run.Ref.BaseCommit, HeadOID: run.Ref.HeadCommit,
		}
		if f.reviewStop {
			store := ingress.Store{Layout: layout, Project: f.root, Repository: item.Source.Repository}
			// Model the frozen dispatch projection. The budget-stop control
			// deliberately lies here to exercise the authoritative receipt check.
			c := ingress.Candidate{
				Project: f.root, SourceRoot: f.root, Source: item.Source, RunID: run.RunID, Attempt: 1,
				TaskID: taskID, Owner: provider.issuer.Audience, StoreID: provider.storeID, Actor: landFixtureActor,
				Executor: "fixture", Kind: executor.TerminalReportEscalate, Reason: executor.EscalationReasonHumanReviewRequest,
				Validation: "observed-committed-head", EventID: "fixture", Sequence: 1, Digest: strings.Repeat("a", 64),
			}
			row, err := store.Insert(ctx, c)
			if err != nil {
				f.t.Fatal(err)
			}
			f.inbox = row.Key
			dir := filepath.Join(layout.Root, "run-outcomes", fmt.Sprintf("%x", sha256.Sum256([]byte(f.root))))
			if err := os.MkdirAll(dir, 0700); err != nil {
				f.t.Fatal(err)
			}
			data := f.evidenceJSON(map[string]any{"version": 1, "store_root": f.root, "source_root": f.root, "run_id": run.RunID, "attempt": 1, "state": "deciding", "candidate": c, "selection": map[string]any{"outcome": "escalated", "exit_code": 3, "provider_terminal": "confirmed", "report_kind": c.Kind}})
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(run.RunID)))), data, 0600); err != nil {
				f.t.Fatal(err)
			}
		}
		if f.deliveries != nil {
			// The two-result scenario gets both verdicts through the built CLI
			// after the provider has released its database connection.
			f.deliveries[item.Key] = taskID
		} else {
			item.ReviewRef = f.recordFixtureReview(provider.transport, taskID, *item)
		}
	}
	if err := provider.transport.Close(); err != nil {
		f.t.Fatal(err)
	}
}

type landEvidenceProvider struct {
	transport *plugin.StdioTransport
	call      taskcoord.Call
	storeID   string
	issuer    daemonproto.AdhocIssuerBootstrap
}

func (f *landFixture) startEvidenceProvider(host *adhoclease.Store) landEvidenceProvider {
	f.t.Helper()
	const audience = "weft-local"
	binary := cliartifact.RepositoryPath("internal/plugin/bundled/staged/weft-local/bin/weft-local")
	tr := plugin.NewStdioTransportNamed(binary, audience)
	for _, entry := range f.environment() {
		key, value, _ := strings.Cut(entry, "=")
		tr.SetEnv(key, value)
	}
	tr.SetEnv("WEFT_PROJECT_ROOT", f.root)
	tr.SetEnv("WEFT_DB", storepaths.ForProjectStore("", f.root).ProjectDB())
	launcher := conformancetest.NewAdhocLauncher(f.t, audience)
	tr.SetEnv(daemonproto.AdhocReferenceBootstrapEnv, string(f.evidenceJSON(launcher.Bootstrap)))
	if err := tr.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		if err := tr.Close(); err != nil {
			f.t.Error(err)
		}
	})
	if _, err := plugin.Handshake(tr, nil); err != nil {
		f.t.Fatalf("evidence provider handshake: %v\n%s", err, tr.Stderr())
	}
	tr.StartReadLoop()
	call := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return sendLandEvidence(ctx, tr, "daemon", method, raw)
	}
	raw, err := call(f.t.Context(), daemonproto.MethodTaskAdhocContract, json.RawMessage(`{"version":2}`))
	if err != nil {
		f.t.Fatal(err)
	}
	contract, err := daemonproto.DecodeAdhocContractResult(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	keys, err := host.ReferenceKeys(f.t.Context(), audience)
	if err != nil {
		f.t.Fatal(err)
	}
	issuer := daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: audience, Keys: keys}
	launcher.Attach(f.t, call, issuer)
	return landEvidenceProvider{transport: tr, call: call, storeID: contract.StoreID, issuer: issuer}
}

func sendLandEvidence(ctx context.Context, tr *plugin.StdioTransport, component, method string, raw json.RawMessage) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := tr.Send(ctx, &plugin.Request{Type: plugin.TypeRequest, Component: component, Method: method, Params: raw})
	if err != nil {
		return nil, err
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return response.Result, nil
}

func (f *landFixture) completeFixtureRun(journal *admissionstore.Store, host *adhoclease.Store, workspaces string,
	provider landEvidenceProvider, engine, taskID string, item *landqueue.Item) adhoclease.LandResultEvidence {
	f.t.Helper()
	ctx := f.t.Context()
	row, _, err := journal.Resolve(ctx, admissionstore.Candidate{
		Scope: "landing-fixture", Kind: "enqueue", Key: item.Key, Digest: item.Source.HeadOID, Placement: "adhoc", FrozenRequest: []byte("{}"),
	}, func() string { return "landing-fixture-" + item.Key })
	if err != nil {
		f.t.Fatal(err)
	}
	admission, err := journal.Stamp(ctx, row, time.Now().UTC())
	if err != nil {
		f.t.Fatal(err)
	}
	grant, err := host.Acquire(ctx, adhoclease.GrantRequest{
		Admission: admission, SourceRoot: f.root, TaskRef: taskID, TTL: time.Minute, Cadence: time.Second,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	ctx = executor.WithLeaseBinding(ctx, grant.Binding())
	binding, err := host.RequestTaskBinding(ctx, grant, provider.issuer.Audience, provider.storeID, landFixtureActor)
	if err != nil {
		f.t.Fatal(err)
	}
	adapter := &taskcoord.Adapter{Authority: host, Grant: grant, Binding: binding, Bootstrap: provider.issuer, Call: provider.call}
	send := func(kind string, command daemonproto.TaskAdhocCommand, phase string) {
		f.t.Helper()
		request, err := adapter.Request(kind, command)
		if err != nil {
			f.t.Fatal(err)
		}
		receipt, err := adapter.Execute(ctx, request)
		if err != nil || receipt.Phase != phase {
			f.t.Fatalf("%s %s: want %s, got %s, %v", item.Key, kind, phase, receipt.Phase, err)
		}
	}
	send("reserve", daemonproto.TaskAdhocCommand{}, "reserved")
	if err := adapter.Activate(ctx); err != nil {
		f.t.Fatal(err)
	}
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		SourceRoot: f.root, BaseDir: workspaces,
		Lease: &executor.ManagedWorktreeLease{Ref: grant.Run.Lease, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	ws, err := provisioner.Provision(ctx, executor.ProvisionOpts{RunID: grant.Run.RunID, TaskID: taskID, Lease: grant.Run.Lease})
	if err != nil {
		f.t.Fatal(err)
	}
	ref := f.runFixtureEngine(ctx, host, grant, ws, engine, item)
	if f.reviewStop {
		reason := executor.EscalationReasonHumanReviewRequest
		if f.budgetStop {
			reason = executor.EscalationReasonBudgetExhausted
		}
		send("escalate", daemonproto.TaskAdhocCommand{Event: &executor.EscalationEvent{TaskID: taskID, Reason: reason, Question: "Review?", Metadata: map[string]string{"lease_branch": ref.Branch, "lease_head": ref.HeadCommit, "gate_name": "verification"}}}, "closing")
	} else {
		send("complete", daemonproto.TaskAdhocCommand{Result: &executor.RunResult{Success: true, WorkspaceResultRef: ref}}, "closing")
	}
	if err := provisioner.Cleanup(ctx, ws); err != nil {
		f.t.Fatal(err)
	}
	if err := host.Fence(ctx, grant); err != nil {
		f.t.Fatal(err)
	}
	send("release", daemonproto.TaskAdhocCommand{}, "closed")
	if f.reviewStop {
		return adhoclease.LandResultEvidence{Ref: *ref, RunID: grant.Run.RunID}
	}
	evidence, err := adhoclease.ReadLandResult(ctx, filepath.Join(f.root, storepaths.DirName, storepaths.DaemonDBFileName), f.root, grant.Run.RunID, landFixtureAttempt)
	if err != nil || evidence.Ref != *ref || evidence.OwnerScope == nil || evidence.OwnerScope.TaskRef != taskID {
		f.t.Fatalf("%s: finalizer receipt did not resolve: %v", item.Key, err)
	}
	return evidence
}

func (f *landFixture) runFixtureEngine(ctx context.Context, host *adhoclease.Store, grant adhoclease.Grant, ws *executor.Workspace,
	engine string, item *landqueue.Item) *executor.WorkspaceResultRef {
	f.t.Helper()
	observer := host.NewProcessObserver(grant)
	const launch = "landing-fixture-engine"
	if err := observer.BeforeStart(ctx, launch+"-"+item.Key); err != nil {
		f.t.Fatal(err)
	}
	result := execproc.Run(ctx, execproc.Spec{
		Binary: engine, Dir: ws.RootDir, Args: []string{item.Source.HeadOID}, Env: f.environment(), ReplaceEnv: true,
		Timeout: 10 * time.Second, WaitDelay: time.Second,
	})
	if result.Class != execproc.Success {
		f.t.Fatalf("fixture engine: %v\n%s", result.Err, result.Stderr)
	}
	// The fixture execs one Git process and waits for it to finish. Record the
	// joined fixture launch through the same observer used by result-branch tests.
	if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: launch + "-" + item.Key, Joined: true, DrainKnown: true}); err != nil {
		f.t.Fatal(err)
	}
	ref, err := executor.CaptureWorkspaceResult(ctx, ws, grant.Run.Lease)
	if err != nil || ref == nil || ref.HeadCommit != item.Source.HeadOID || ref.BaseCommit != item.Source.BaseOID {
		f.t.Fatalf("%s: unexpected retained result %+v: %v", item.Key, ref, err)
	}
	return ref
}

func (f *landFixture) evidenceJSON(value any) json.RawMessage {
	f.t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

func (f *landFixture) createEvidenceRow(tr *plugin.StdioTransport, entity string, body any) string {
	f.t.Helper()
	params := f.evidenceJSON(map[string]any{"entity": entity, "body": body})
	raw, err := sendLandEvidence(f.t.Context(), tr, "storage", "create", params)
	if err != nil {
		f.t.Fatalf("create %s: %v", entity, err)
	}
	var row struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &row); err != nil || row.ID == "" {
		f.t.Fatalf("create %s returned no row identity: %s, %v", entity, raw, err)
	}
	return row.ID
}

func (f *landFixture) recordFixtureReview(tr *plugin.StdioTransport, taskID string, item landqueue.Item) string {
	f.t.Helper()
	f.git("checkout", "-q", "--detach", item.Source.HeadOID)
	defer f.git("checkout", "-q", "operator")
	params := f.evidenceJSON(map[string]string{
		"task_id": taskID, "root": f.root, "base_ref": item.Source.BaseOID, "guidance": "Review the full fixture result",
	})
	raw, err := sendLandEvidence(f.t.Context(), tr, "code", "review", params)
	if err != nil {
		f.t.Fatalf("review %s: %v", item.Key, err)
	}
	var reply struct {
		ReviewID string `json:"review_result_id"`
		Status   string `json:"status"`
		Kind     string `json:"review_kind"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || reply.ReviewID == "" || reply.Status != "approved" || reply.Kind != "static" {
		f.t.Fatalf("review %s did not record a static verdict: %s, %v", item.Key, raw, err)
	}
	return reply.ReviewID
}
