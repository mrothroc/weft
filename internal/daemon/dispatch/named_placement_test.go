package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	iexe "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// fakeNamedPlacements answers the dispatch placement port from a fixed table.
type fakeNamedPlacements struct {
	providers map[string]NamedPlacementProvider
	refusals  map[string]error
	calls     atomic.Int64
}

func (f *fakeNamedPlacements) ResolvePlacement(_ context.Context, name string) (NamedPlacementProvider, error) {
	f.calls.Add(1)
	if err := f.refusals[name]; err != nil {
		return NamedPlacementProvider{}, err
	}
	if provider, ok := f.providers[name]; ok {
		return provider, nil
	}
	return NamedPlacementProvider{}, &daemonproto.UnregisteredPlacementError{Placement: name}
}

func namedPlacementService(t *testing.T, placements *fakeNamedPlacements) (*Service, *atomic.Int64) {
	t.Helper()
	service, ownerCalls := adr0020AdhocOnlyService(t)
	service.deps.Placements = placements
	return service, ownerCalls
}

// TestNamedPlacementHostSeam covers approved design §§1–2 at the host seam:
// a registered placement passes normalization, and each host refusal is
// typed and happens before any task-owner call.
func TestNamedPlacementHostSeam(t *testing.T) {
	input := EnqueueInput{TaskID: "task-1"}
	t.Run("registered placement is not refused by normalization", func(t *testing.T) {
		placements := &fakeNamedPlacements{providers: map[string]NamedPlacementProvider{"edge-1": {Owner: "fixture", Component: "daemon", TaskOwner: "fixture", SameOwner: true}}}
		service, _ := namedPlacementService(t, placements)
		_, err := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "edge-1", EnqueueInput: input}, ConfigSnapshot{})
		if err != nil && strings.Contains(err.Error(), "placement must be pool or adhoc") {
			t.Fatalf("registered placement refused by normalization: %v", err)
		}
		if placements.calls.Load() != 1 {
			t.Fatalf("placement port calls = %d, want 1", placements.calls.Load())
		}
	})
	t.Run("unregistered placement is a typed host refusal before any effect", func(t *testing.T) {
		placements := &fakeNamedPlacements{}
		service, ownerCalls := namedPlacementService(t, placements)
		prepared, err := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "edge-1", EnqueueInput: input}, ConfigSnapshot{})
		var refusal *daemonproto.UnregisteredPlacementError
		if !errors.As(err, &refusal) || refusal.Placement != "edge-1" || prepared != nil || ownerCalls.Load() != 0 {
			t.Fatalf("want UnregisteredPlacementError before effects: prepared=%v err=%v owner_calls=%d", prepared, err, ownerCalls.Load())
		}
	})
	t.Run("disabled provider is a distinct typed host refusal before any effect", func(t *testing.T) {
		placements := &fakeNamedPlacements{refusals: map[string]error{"edge-1": &daemonproto.DisabledPlacementProviderError{Placement: "edge-1", Reason: daemonproto.PlacementProviderInactive}}}
		service, ownerCalls := namedPlacementService(t, placements)
		prepared, err := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "edge-1", EnqueueInput: input}, ConfigSnapshot{})
		var refusal *daemonproto.DisabledPlacementProviderError
		var unregistered *daemonproto.UnregisteredPlacementError
		if !errors.As(err, &refusal) || errors.As(err, &unregistered) || prepared != nil || ownerCalls.Load() != 0 {
			t.Fatalf("want DisabledPlacementProviderError before effects: prepared=%v err=%v owner_calls=%d", prepared, err, ownerCalls.Load())
		}
	})
	t.Run("a different pinned task owner is refused by the host before negotiation", func(t *testing.T) {
		placements := &fakeNamedPlacements{providers: map[string]NamedPlacementProvider{"edge-1": {Owner: "other-plugin", Component: "daemon", TaskOwner: "fixture"}}}
		service, ownerCalls := namedPlacementService(t, placements)
		prepared, err := service.PrepareDispatch(t.Context(), DispatchInput{Placement: "edge-1", EnqueueInput: input}, ConfigSnapshot{})
		var refusal *daemonproto.PlacementOwnerMismatchError
		if !errors.As(err, &refusal) || refusal.Placement != "edge-1" || refusal.TaskOwner != "fixture" || prepared != nil || ownerCalls.Load() != 0 {
			t.Fatalf("want PlacementOwnerMismatchError before negotiation: prepared=%v err=%v owner_calls=%d", prepared, err, ownerCalls.Load())
		}
	})
	t.Run("pool and adhoc never consult the placement port", func(t *testing.T) {
		placements := &fakeNamedPlacements{}
		service, _ := namedPlacementService(t, placements)
		for _, name := range []string{"", "pool", "adhoc"} {
			_, _ = service.PrepareDispatch(t.Context(), DispatchInput{Placement: name, EnqueueInput: input}, ConfigSnapshot{})
		}
		if placements.calls.Load() != 0 {
			t.Fatalf("built-in placements consulted the named port %d times", placements.calls.Load())
		}
	})
}

type namedPlacementRPC struct {
	t                *testing.T
	contract         daemonproto.PlacementProviderContractResult
	contractRaw      json.RawMessage
	enqueueErr       error
	calls            []string
	envelopes        []json.RawMessage
	request          daemonproto.PlacementEnqueueRequest
	accepted         daemonproto.EnqueueResult
	digest           string
	uploads          []json.RawMessage
	uploadErr        error
	expire           bool
	loseEnqueueReply bool
	loseUploadReply  bool
	receipt          json.RawMessage
	staged           int
	terminalReply    func(daemonproto.PlacementTerminalReceiptParams) (json.RawMessage, error)
}

func (f *namedPlacementRPC) call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	f.t.Helper()
	f.calls = append(f.calls, method)
	switch method {
	case daemonproto.MethodPlacementProviderContract:
		params, err := daemonproto.DecodePlacementProviderContractParams(raw)
		if err != nil || params.Placement != f.contract.Placement {
			f.t.Fatalf("invalid contract request: %s, %v", raw, err)
		}
		if f.contractRaw != nil {
			return f.contractRaw, nil
		}
		return json.Marshal(f.contract)
	case daemonproto.MethodEnqueue:
		f.envelopes = append(f.envelopes, slices.Clone(raw))
		params, req, err := daemonproto.DecodePlacementEnqueueParams(raw, f.contract)
		if err != nil {
			f.t.Fatalf("invalid named enqueue: %v", err)
		}
		f.request = req
		if f.enqueueErr != nil {
			return nil, f.enqueueErr
		}
		f.digest = params.RequestDigest
		f.accepted = daemonproto.EnqueueResult{
			RunContractVersion: f.contract.RunContractVersion,
			AdmissionKey:       req.AdmissionKey, RunAdmission: req.Run,
			Status: "accepted", DedupNamespaceID: f.contract.DedupNamespaceID,
		}
		if f.loseEnqueueReply {
			f.loseEnqueueReply = false
			return nil, errNamedFixtureLostEnqueue
		}
		return json.Marshal(f.accepted)
	case daemonproto.MethodPlacementUploadWorkspace:
		f.uploads = append(f.uploads, slices.Clone(raw))
		req, err := daemonproto.DecodeWorkspaceUploadRequest(raw, f.accepted, f.request, f.digest, namedFixtureSourceRef)
		if err != nil {
			f.t.Fatalf("invalid named workspace upload: %v", err)
		}
		if f.expire {
			pe, err := daemonproto.EncodePlacementError(&daemonproto.WorkspaceAdmissionExpiredError{PlacementTerminalReceiptParams: req.PlacementTerminalReceiptParams})
			if err != nil {
				f.t.Fatal(err)
			}
			return nil, namedFixtureProtocolError(f.t, pe)
		}
		if f.uploadErr != nil {
			return nil, f.uploadErr
		}
		if f.receipt == nil {
			f.staged++
			f.receipt, err = json.Marshal(daemonproto.WorkspaceUploadReceipt{WorkspaceUploadRequest: req, WorkspaceUploadResult: daemonproto.WorkspaceUploadResult{ArtifactURI: "archive/1", SHA256: strings.Repeat("a", 64)}})
			if err != nil {
				f.t.Fatal(err)
			}
		}
		if f.loseUploadReply {
			f.loseUploadReply = false
			return nil, errors.New("lost upload reply")
		}
		return f.receipt, nil
	case daemonproto.MethodPlacementTerminalReceipt:
		expected := daemonproto.PlacementTerminalReceiptParams{
			RunAdmission: f.accepted.RunAdmission, AdmissionKey: f.accepted.AdmissionKey, DedupNamespaceID: f.accepted.DedupNamespaceID,
		}
		if _, err := daemonproto.DecodePlacementTerminalReceiptParams(raw, expected); err != nil {
			f.t.Fatalf("invalid terminal receipt request: %v", err)
		}
		if _, bounded := ctx.Deadline(); !bounded {
			f.t.Fatal("terminal receipt read has no deadline")
		}
		if f.terminalReply != nil {
			return f.terminalReply(expected)
		}
		return json.Marshal(daemonproto.PlacementTerminalReceiptResult{PlacementTerminalReceiptParams: expected})
	default:
		f.t.Fatalf("unexpected provider method %q", method)
		return nil, nil
	}
}

type namedPlacementHydrator struct {
	*iexe.MapHydrator
	calls int
}

func (h *namedPlacementHydrator) Hydrate(ctx context.Context, input map[string]any) (*iexe.Quest, error) {
	h.calls++
	return h.MapHydrator.Hydrate(ctx, input)
}

func namedPlacementFixture(t *testing.T) (*Service, *namedPlacementRPC, *namedPlacementHydrator, DispatchInput) {
	t.Helper()
	rpc := &namedPlacementRPC{t: t, contract: daemonproto.PlacementProviderContractResult{
		Placement: "edge-1", Contract: daemonproto.PlacementProviderContractV1,
		RunContractVersion: daemonproto.RunContractVersion, WorkerRunContractVersion: daemonproto.WorkerRunContractVersion,
		ExecutionSettingsVersion: executor.ExecutionSettingsVersion, RunStateVersion: 1,
		DelegatedGatesVersion: 1, ManagedWorkspace: true, DedupNamespaceID: "edge-ledger",
		ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex"}},
	}}
	service, _ := namedPlacementService(t, &fakeNamedPlacements{providers: map[string]NamedPlacementProvider{
		"edge-1": {Owner: "fixture", Component: "daemon", TaskOwner: "fixture", SameOwner: true, Call: rpc.call},
	}})
	service.deps.MintRunID = func() string { return "named-run" }
	service.deps.SourceRevision = func(context.Context, string) (string, error) { return namedFixtureSourceRef, nil }
	hydrator := &namedPlacementHydrator{MapHydrator: iexe.NewMapHydrator()}
	service.deps.Hydration.Hydrator = hydrator
	return service, rpc, hydrator, DispatchInput{Placement: "edge-1", EnqueueInput: EnqueueInput{TaskID: "task", AdmissionKey: "named-key"}}
}

func TestNamedPlacementAdmission(t *testing.T) {
	service, rpc, hydrator, input := namedPlacementFixture(t)
	input.ImageSelection = "images/example-1"
	prepared, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{DefaultExecutor: "host-only"})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	if !slices.Equal(rpc.calls, []string{daemonproto.MethodPlacementProviderContract}) {
		t.Fatalf("prepare provider calls = %v", rpc.calls)
	}
	out, err := prepared.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out.Placement != input.Placement || out.RunID != "named-run" || out.AdmissionKey != input.AdmissionKey {
		t.Fatalf("unexpected dispatch outcome: %+v", out)
	}
	if len(rpc.envelopes) != 1 || hydrator.calls != 1 || rpc.request.Run.RunID != out.RunID || rpc.request.RequiredEngine != "" || rpc.request.ImageSelection != input.ImageSelection ||
		rpc.request.Workflow == nil || rpc.request.Workflow.StartState != "resumed" || rpc.request.Workflow.TargetState != "done" {
		t.Fatalf("unexpected enqueue: sends=%d hydrations=%d request=%+v", len(rpc.envelopes), hydrator.calls, rpc.request)
	}
}

func TestNamedPlacementRefusesSessionAffinityBeforeEffects(t *testing.T) {
	service, rpc, hydrator, input := namedPlacementFixture(t)
	workflow := strings.Replace(resumedWorkflow, "name: first, executor_action: implement", "name: first, executor_action: implement, execution: {session_affinity: first}", 1)
	resolver, err := process.NewProcessResolver(t.Context(), service.deps.ProjectRoot, process.NewProcessProviderFromMap(map[string][]byte{"fixture": []byte(workflow)}))
	if err != nil {
		t.Fatal(err)
	}
	service.deps.ProcessResolver = resolver
	_, err = service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if err == nil || !strings.Contains(err.Error(), "session_affinity") {
		t.Fatalf("want session_affinity diagnostic, got %v", err)
	}
	assertNoNamedPlacementEffects(t, service, rpc, hydrator)
}

func TestNamedPlacementDecodesProviderRefusal(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	raw := []byte(`{"type":"response","request_id":"fixture","error":{"code":"PLACEMENT_PROVIDER_REFUSED","message":"provider text","details":{"placement":"edge-1","provider_code":"ENGINE_NOT_IN_IMAGE","retryable":false}}}`)
	var response transport.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	response.Error.CaptureResponseErrorWire(raw, "fixture")
	rpc.enqueueErr = response.Error
	prepared, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	_, err = prepared.Submit(t.Context())
	var refusal *daemonproto.PlacementProviderRefusalError
	if !errors.As(err, &refusal) || refusal.ProviderCode != "ENGINE_NOT_IN_IMAGE" || refusal.Retryable || refusal.Placement != input.Placement {
		t.Fatalf("want typed provider refusal, got %v", err)
	}
}

func TestNamedPlacementRejectsMalformedContractBeforeEffects(t *testing.T) {
	service, rpc, hydrator, input := namedPlacementFixture(t)
	rpc.contractRaw = json.RawMessage(`{"placement":"edge-1"}`)
	_, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if err == nil || !slices.Equal(rpc.calls, []string{daemonproto.MethodPlacementProviderContract}) {
		t.Fatalf("want contract refusal after negotiation, got %v with calls %v", err, rpc.calls)
	}
	assertNoNamedPlacementEffects(t, service, rpc, hydrator)
}

func assertNoNamedPlacementEffects(t *testing.T, service *Service, rpc *namedPlacementRPC, hydrator *namedPlacementHydrator) {
	t.Helper()
	if len(rpc.envelopes) != 0 || hydrator.calls != 0 {
		t.Fatalf("refusal had effects: enqueues=%d hydrations=%d", len(rpc.envelopes), hydrator.calls)
	}
	if _, err := os.Stat(filepath.Join(service.deps.ProjectRoot, ".weft", "daemon.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("admission journal must be absent, stat error: %v", err)
	}
}

func TestNamedPlacementReplaysFrozenEnqueue(t *testing.T) {
	service, rpc, hydrator, input := namedPlacementFixture(t)
	mints := 0
	service.deps.MintRunID = func() string {
		mints++
		return "named-run"
	}
	dispatch := func() (DispatchOutcome, error) {
		p, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		defer p.FinalizeSession(t.Context())
		return p.Submit(t.Context())
	}
	lost := &transport.ProtocolError{Code: "UNAVAILABLE", Message: "lost reply"}
	rpc.enqueueErr = lost
	first, err := dispatch()
	if !errors.Is(err, lost) {
		t.Fatalf("want the original provider error, got %v", err)
	}
	rpc.enqueueErr = nil
	service.deps.PrerequisitePolicy = func(context.Context, DispatchTask, bool) (PrerequisiteResult, error) {
		t.Fatal("replay consulted mutable prerequisite policy")
		return PrerequisiteResult{}, nil
	}
	second, err := dispatch()
	if err != nil {
		t.Fatal(err)
	}
	if first.RunID != second.RunID || first.AdmissionKey != second.AdmissionKey ||
		first.Placement != second.Placement || !first.DispatchedAt.Equal(second.DispatchedAt) ||
		first.WorkspaceState != "" || second.WorkspaceState != admissionstore.WorkspaceStaged ||
		mints != 1 || hydrator.calls != 1 || len(rpc.envelopes) != 2 ||
		!slices.Equal(rpc.envelopes[0], rpc.envelopes[1]) {
		t.Fatalf("replay changed submission: first=%+v second=%+v mints=%d hydrations=%d enqueues=%d",
			first, second, mints, hydrator.calls, len(rpc.envelopes))
	}
}

func TestNamedPlacementRejectsInvalidImageBeforeEffects(t *testing.T) {
	service, rpc, hydrator, input := namedPlacementFixture(t)
	input.ImageSelection = strings.Repeat("a", daemonproto.MaxPlacementImageSelectionBytes+1)
	_, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if err == nil || !strings.Contains(err.Error(), "image selection") {
		t.Fatalf("want invalid image selection diagnostic, got %v", err)
	}
	assertNoNamedPlacementEffects(t, service, rpc, hydrator)
}

type shippedWorkflowTaskPolicy struct{ resumedPolicy }

func (shippedWorkflowTaskPolicy) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "software-engineering", nil
}

func (shippedWorkflowTaskPolicy) ResolveWorkflowStartState(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
	return WorkflowStartStateAnswer{StartState: "todo", ProcessName: "software-engineering", Source: "status"}, nil
}

func TestNamedPlacementRefusesShippedDefaultBeforeAdmission(t *testing.T) {
	service, rpc, hydrator, input := namedPlacementFixture(t)
	const workflow = "software-engineering"
	resolver, err := process.NewProcessResolver(t.Context(), service.deps.ProjectRoot,
		process.NewProcessProviderFromMap(map[string][]byte{workflow: sdlccontract.MustRead(workflow)}))
	if err != nil {
		t.Fatal(err)
	}
	service.deps.ProcessResolver = resolver
	service.deps.Hydration.Lifecycle = shippedWorkflowTaskPolicy{}
	service.deps.WorkflowStartStateResolver = shippedWorkflowTaskPolicy{}
	service.deps.MintRunID = func() string {
		t.Fatal("unsupported workflow reached admission")
		return ""
	}

	prepared, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	assertNoNamedPlacementEffects(t, service, rpc, hydrator)
	var refusal *executor.ExecutionPlacementError
	if prepared != nil || !errors.As(err, &refusal) || refusal.Placement != input.Placement {
		t.Fatalf("want execution placement refusal for %s, got %v", input.Placement, err)
	}
	for _, want := range []string{"artifact_hook", input.Placement, "choose a placement that supports"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("workflow refusal %q must include %q", err, want)
		}
	}
	if !slices.Equal(rpc.calls, []string{daemonproto.MethodPlacementProviderContract}) {
		t.Fatalf("provider calls = %v, want negotiation only", rpc.calls)
	}
}

const namedFixtureSourceRef = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func submitNamedFixture(t *testing.T, service *Service, input DispatchInput) (DispatchOutcome, admissionstore.Record, error) {
	t.Helper()
	prepared, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	out, err := prepared.Submit(t.Context())
	return out, prepared.admission, err
}

func readNamedSubmission(t *testing.T, service *Service, record admissionstore.Record) admissionstore.Submission {
	t.Helper()
	state, err := service.journal().ReadSubmission(t.Context(), record)
	if err != nil {
		t.Fatalf("read named submission: %v", err)
	}
	return state
}

func TestNamedPlacementRestartResumesUpload(t *testing.T) {
	service, rpc, hydrator, input := namedPlacementFixture(t)
	mints := 0
	service.deps.MintRunID = func() string {
		mints++
		return "named-run"
	}
	rpc.uploadErr = errors.New("upload temporarily unavailable")
	first, record, err := submitNamedFixture(t, service, input)
	if err == nil || first.WorkspaceState != admissionstore.WorkspacePending || !strings.Contains(err.Error(), first.RunID) || !strings.Contains(err.Error(), "exact-key replay") {
		t.Fatalf("want accepted run with resumable upload error, got %v", err)
	}
	state := readNamedSubmission(t, service, record)
	if state.Outcome != "accepted" {
		t.Fatalf("pending upload journal outcome = %q", state.Outcome)
	}
	rpc.uploadErr = nil
	restartDeps := service.deps
	restartDeps.SourceRevision = func(context.Context, string) (string, error) {
		t.Fatal("replay resolved current source revision")
		return "", nil
	}
	restarted := NewService(restartDeps)
	second, _, err := submitNamedFixture(t, restarted, input)
	if err != nil || first.RunID != second.RunID || first.AdmissionKey != second.AdmissionKey || second.WorkspaceState != admissionstore.WorkspaceStaged {
		t.Fatalf("restart changed admission: first=%+v second=%+v err=%v", first, second, err)
	}
	if mints != 1 || hydrator.calls != 1 || len(rpc.envelopes) != 1 || len(rpc.uploads) != 2 {
		t.Fatalf("restart effects: mints=%d hydrations=%d enqueue=%d upload=%d", mints, hydrator.calls, len(rpc.envelopes), len(rpc.uploads))
	}
	assertNamedWorkspace(t, readNamedSubmission(t, restarted, record), "workspace_receipt")
}

func TestNamedPlacementLostUploadResponse(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.loseUploadReply = true
	first, record, err := submitNamedFixture(t, service, input)
	if err == nil || rpc.staged != 1 {
		t.Fatalf("want a committed upload with lost reply, got staged=%d err=%v", rpc.staged, err)
	}
	second, _, err := submitNamedFixture(t, service, input)
	if err != nil || first.RunID != second.RunID || first.AdmissionKey != second.AdmissionKey || rpc.staged != 1 ||
		len(rpc.uploads) != 2 || !slices.Equal(rpc.uploads[0], rpc.uploads[1]) {
		t.Fatalf("workspace replay changed request or effect: uploads=%d staged=%d err=%v", len(rpc.uploads), rpc.staged, err)
	}
	assertNamedWorkspace(t, readNamedSubmission(t, service, record), "workspace_receipt")
	if _, _, err := submitNamedFixture(t, service, input); err != nil || len(rpc.uploads) != 2 {
		t.Fatalf("recorded receipt did not suppress upload: uploads=%d err=%v", len(rpc.uploads), err)
	}
}

var errNamedFixtureLostEnqueue = errors.New("lost enqueue reply")

func TestNamedPlacementLostEnqueueResponseJournaled(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.loseEnqueueReply = true
	first, record, err := submitNamedFixture(t, service, input)
	if !errors.Is(err, errNamedFixtureLostEnqueue) || rpc.accepted.Status != "accepted" {
		t.Fatalf("want lost enqueue error, got %v", err)
	}
	state := readNamedSubmission(t, service, record)
	if state.Outcome != "unknown" || !slices.Equal(state.Request, rpc.envelopes[0]) || len(rpc.uploads) != 0 {
		t.Fatalf("uncertain enqueue was not journaled before upload: outcome=%q uploads=%d", state.Outcome, len(rpc.uploads))
	}
	second, _, err := submitNamedFixture(t, NewService(service.deps), input)
	if err != nil || first.RunID != second.RunID || first.AdmissionKey != second.AdmissionKey ||
		len(rpc.envelopes) != 2 || !slices.Equal(rpc.envelopes[0], rpc.envelopes[1]) {
		t.Fatalf("enqueue replay changed submission: sends=%d err=%v", len(rpc.envelopes), err)
	}
	if got := readNamedSubmission(t, service, record).Outcome; got != "accepted" {
		t.Fatalf("journal outcome after replay = %q", got)
	}
}

func TestNamedPlacementWorkspaceExpired(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.expire = true
	assertExpired := func(out DispatchOutcome, err error) {
		t.Helper()
		var expiry *daemonproto.WorkspaceAdmissionExpiredError
		if !errors.As(err, &expiry) || out.RunID != "named-run" || out.AdmissionKey != input.AdmissionKey ||
			out.WorkspaceState != admissionstore.WorkspaceExpired ||
			expiry.RunAdmission.RunID != out.RunID || expiry.AdmissionKey != rpc.accepted.AdmissionKey {
			t.Fatalf("want confirmed expiry with accepted run and key, got %+v err=%v", out, err)
		}
	}
	first, record, err := submitNamedFixture(t, service, input)
	assertExpired(first, err)
	assertNamedWorkspace(t, readNamedSubmission(t, service, record), "expired")
	calls := len(rpc.calls)
	second, _, err := submitNamedFixture(t, NewService(service.deps), input)
	assertExpired(second, err)
	if first != second || len(rpc.calls) != calls {
		t.Fatalf("expired replay changed outcome or contacted provider: calls=%d want %d", len(rpc.calls), calls)
	}
}

func TestNamedPlacementNonRetryableRefusalSeals(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.enqueueErr = namedFixtureRefusal(t, false)
	_, record, err := submitNamedFixture(t, service, input)
	var refusal *daemonproto.PlacementProviderRefusalError
	if !errors.As(err, &refusal) || refusal.Retryable {
		t.Fatalf("want non-retryable refusal, got %v", err)
	}
	if state := readNamedSubmission(t, service, record); !state.Sealed || state.Outcome != "rejected" {
		t.Fatalf("non-retryable refusal not sealed: outcome=%q sealed=%v", state.Outcome, state.Sealed)
	}
	_, _, err = submitNamedFixture(t, service, input)
	if !errors.Is(err, admissionstore.ErrRejected) || len(rpc.envelopes) != 1 || len(rpc.uploads) != 0 {
		t.Fatalf("sealed replay reached provider effects: enqueue=%d upload=%d err=%v", len(rpc.envelopes), len(rpc.uploads), err)
	}
}

func TestNamedPlacementRetryableRefusalAllowsResend(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.enqueueErr = namedFixtureRefusal(t, true)
	_, record, err := submitNamedFixture(t, service, input)
	var refusal *daemonproto.PlacementProviderRefusalError
	if !errors.As(err, &refusal) || !refusal.Retryable {
		t.Fatalf("want retryable refusal, got %v", err)
	}
	if state := readNamedSubmission(t, service, record); state.Sealed || state.Outcome != "unknown" {
		t.Fatalf("retryable refusal was not left unresolved: outcome=%q sealed=%v", state.Outcome, state.Sealed)
	}
	rpc.enqueueErr = nil
	if _, _, err := submitNamedFixture(t, service, input); err != nil || len(rpc.envelopes) != 2 ||
		!slices.Equal(rpc.envelopes[0], rpc.envelopes[1]) {
		t.Fatalf("retryable refusal did not allow exact resend: enqueue=%d err=%v", len(rpc.envelopes), err)
	}
}

func namedFixtureRefusal(t *testing.T, retryable bool) error {
	t.Helper()
	pe, err := daemonproto.EncodePlacementError(&daemonproto.PlacementProviderRefusalError{
		Placement: "edge-1", ProviderCode: "ENGINE_CAPABILITY_UNAVAILABLE", Retryable: retryable,
	})
	if err != nil {
		t.Fatal(err)
	}
	return namedFixtureProtocolError(t, pe)
}

func namedFixtureProtocolError(t *testing.T, pe *transport.ProtocolError) error {
	t.Helper()
	raw, err := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "fixture", Error: pe})
	if err != nil {
		t.Fatal(err)
	}
	pe.CaptureResponseErrorWire(raw, "fixture")
	return pe
}

func TestNamedPlacementRecoveryShowsWorkspaceState(t *testing.T) {
	service, _, _, input := namedPlacementFixture(t)
	out, _, err := submitNamedFixture(t, service, input)
	if err != nil {
		t.Fatal(err)
	}
	view, err := service.journal().InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: out.AdmissionKey, RunID: out.RunID}, "test")
	if err != nil {
		t.Fatalf("inspect named workspace recovery: %v", err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"workspace_state":"staged"`) {
		t.Fatal("recovery inspection omitted staged workspace state")
	}
	if strings.Contains(string(raw), "archive/1") || strings.Contains(string(raw), "task_spec") {
		t.Fatal("recovery inspection exposed provider artifact or hydrated task")
	}
}

func assertNamedWorkspace(t *testing.T, state admissionstore.Submission, field string) {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Named map[string]json.RawMessage
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire.Named[field]) == 0 {
		t.Fatalf("named journal missing %q", field)
	}
}

func TestNamedPlacementRequiresSourceRevisionBeforeEffects(t *testing.T) {
	for _, name := range []string{"missing port", "unresolved HEAD"} {
		t.Run(name, func(t *testing.T) {
			service, rpc, hydrator, input := namedPlacementFixture(t)
			service.deps.SourceRevision = nil
			if name == "unresolved HEAD" {
				service.deps.SourceRevision = func(_ context.Context, root string) (string, error) {
					if root != service.deps.ProjectRoot {
						t.Fatalf("source lookup used %q, want canonical project root", root)
					}
					return "", errors.New("unborn HEAD")
				}
			}
			prepared, err := service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
			if err == nil || prepared != nil {
				if prepared != nil {
					prepared.FinalizeSession(t.Context())
				}
				t.Fatalf("expected source refusal before admission, got %v", err)
			}
			assertNoNamedPlacementEffects(t, service, rpc, hydrator)
			if len(rpc.calls) != 0 {
				t.Fatalf("source refusal called provider: %v", rpc.calls)
			}
		})
	}
}

func TestNamedPlacementUnverifiedExpiryRemainsPending(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	rpc.uploadErr = &daemonproto.WorkspaceAdmissionExpiredError{}
	out, record, err := submitNamedFixture(t, service, input)
	var expired *daemonproto.WorkspaceAdmissionExpiredError
	if err == nil || errors.As(err, &expired) || out.WorkspaceState != admissionstore.WorkspacePending {
		t.Fatalf("unverified expiry escaped the pending state: state=%q err=%v", out.WorkspaceState, err)
	}
	rpc.uploadErr = nil
	out, _, err = submitNamedFixture(t, NewService(service.deps), input)
	if err != nil || out.WorkspaceState != admissionstore.WorkspaceStaged || len(rpc.uploads) != 2 {
		t.Fatalf("unverified expiry blocked upload replay: state=%q uploads=%d err=%v", out.WorkspaceState, len(rpc.uploads), err)
	}
	assertNamedWorkspace(t, readNamedSubmission(t, service, record), "workspace_receipt")
}

// A staged workspace receipt is stored submission state. Maintenance strictly
// decodes every submission state, so a staged named run must not block export.
func TestNamedPlacementStagedWorkspaceKeepsMaintenanceExport(t *testing.T) {
	service, rpc, _, input := namedPlacementFixture(t)
	if _, _, err := submitNamedFixture(t, service, input); err != nil || rpc.staged != 1 {
		t.Fatalf("stage named workspace: staged=%d err=%v", rpc.staged, err)
	}
	if _, err := service.journal().ExportForMaintenance(t.Context()); err != nil {
		t.Fatalf("maintenance export refused a staged named submission: %v", err)
	}
}
