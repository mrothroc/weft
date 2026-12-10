package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
)

type guardedModeQueue struct {
	admissionQueue
	version    int
	modes      []string
	reserveIDs []string
	effects    []string
}

type guardedModeBackend struct {
	daemonproto.DispatchLifecycleBackend
	queue *guardedModeQueue
}

func (q *guardedModeQueue) ProviderName() string { return "fixture-daemon" }

func (q *guardedModeQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return NewCheckedLifecycleBackend(guardedModeBackend{q.receiptProvider(), q}), nil
}

func (q *guardedModeQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	q.effects = append(q.effects, "submit")
	return q.admissionQueue.SubmitGuarded(ctx, p)
}

func (b guardedModeBackend) Contract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	result, err := b.DispatchLifecycleBackend.Contract(ctx)
	if err != nil {
		return result, err
	}
	result.Version = b.queue.version
	// Use wire keys so this regression test can run against the old decoder.
	raw, err := json.Marshal(struct {
		daemonproto.DispatchLifecycleContractResult
		Modes []string `json:"guarded_dispatch_modes,omitempty"`
	}{result, b.queue.modes})
	if err != nil {
		return result, err
	}
	return daemonproto.DecodeDispatchLifecycleContractResult(raw)
}

func (b guardedModeBackend) Reserve(ctx context.Context, p daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error) {
	b.queue.reserveIDs = append(b.queue.reserveIDs, p.PreparationID)
	b.queue.effects = append(b.queue.effects, "reserve")
	return b.DispatchLifecycleBackend.Reserve(ctx, p)
}

type guardedModeUploader struct {
	workspaceOptionsFixture
	queue *guardedModeQueue
}

func (u *guardedModeUploader) Upload(ctx context.Context, task, root string) (*daemonproto.WorkspaceUploadResult, error) {
	u.queue.effects = append(u.queue.effects, "upload")
	return u.workspaceOptionsFixture.Upload(ctx, task, root)
}

type guardedModeFixture struct {
	service  *Service
	queue    *guardedModeQueue
	uploader *guardedModeUploader
	creator  *countCreator
	mints    int
	path     string
}

func newGuardedModeFixture(t *testing.T, version int, modes []string) *guardedModeFixture {
	t.Helper()
	root := t.TempDir()
	queue := &guardedModeQueue{version: version, modes: modes}
	f := &guardedModeFixture{
		queue: queue, uploader: &guardedModeUploader{queue: queue}, creator: new(countCreator),
		path: filepath.Join(root, "daemon.db"),
	}
	f.service = NewService(Deps{
		ProjectRoot: root, Enqueuer: f.queue, ProcessResolver: fixtureresolver.New(t),
		TaskCreator: f.creator, WorkspaceUploader: f.uploader, AdmissionJournal: admissionstore.New(f.path),
		MintRunID: func() string { f.mints++; return "fixture-run" },
	})
	return f
}

func guardedModeInput(target string) DispatchInput {
	return DispatchInput{Placement: "pool", EnqueueInput: EnqueueInput{
		TaskID: "task", Prompt: "payload", ProjectID: "container", Workflow: "simple-pipeline",
		Target: target, Executor: "engine", AdmissionKey: "requested-key",
	}}
}

func assertGuardedModeRefusal(t *testing.T, err error, modes []string) {
	t.Helper()
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire.Code != daemonproto.CodeInvalidParams {
		t.Fatalf("expected typed dispatch mode refusal, got %v", err)
	}
	refusal, decodeErr := daemonproto.DecodeDispatchModeRefusal(wire)
	if decodeErr != nil || refusal.ErrorKind != daemonproto.ErrorKindDispatchModeUnsupported || refusal.Rule != daemonproto.DispatchModeRule || refusal.Mode != daemonproto.DispatchModePush || !slices.Equal(refusal.SupportedModes, modes) {
		t.Fatalf("unexpected wire refusal %+v, %v", refusal, decodeErr)
	}
	d := DiagnoseAdmissionPolicy(err)
	if d == nil || d.Code != daemonproto.CodeInvalidParams || d.ErrorKind != refusal.ErrorKind {
		t.Fatalf("unexpected public diagnostic %+v", d)
	}
	if d.Details["error_kind"] != refusal.ErrorKind || d.Details["provider"] != "fixture-daemon" || d.Details["rule"] != refusal.Rule || d.Details["mode"] != refusal.Mode || d.Details["submission_outcome"] != string(SubmissionNotSubmitted) {
		t.Fatalf("unexpected public diagnostic %+v", d)
	}
	want := "has not advertised guarded dispatch modes"
	if len(modes) != 0 {
		want = "[" + strings.Join(modes, ", ") + "]"
		if got, _ := d.Details["supported_modes"].([]string); !slices.Equal(got, modes) {
			t.Errorf("public diagnostic lost modes: %v", d.Details)
		}
	}
	for _, message := range []string{err.Error(), d.Message} {
		for _, piece := range []string{"fixture-daemon", "push", want} {
			if !strings.Contains(message, piece) {
				t.Errorf("message %q lacks %q", message, piece)
			}
		}
	}
}

func TestGuardedPushModeRefusesBeforePreparation(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		version      int
		modes        []string
		promptOnly   bool
	}{
		{"poll_only_remote_task", "remote", 2, []string{daemonproto.DispatchModePoll}, false},
		{"poll_only_cloud_task", "cloud", 2, []string{daemonproto.DispatchModePoll}, false},
		{"poll_only_remote_prompt", "remote", 2, []string{daemonproto.DispatchModePoll}, true},
		{"poll_only_cloud_prompt", "cloud", 2, []string{daemonproto.DispatchModePoll}, true},
		// Remove the v1 rows with "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
		{"v1_remote_task", "remote", 1, nil, false},
		{"v1_cloud_prompt", "cloud", 1, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGuardedModeFixture(t, tc.version, tc.modes)
			input := guardedModeInput(tc.target)
			if tc.promptOnly {
				input.TaskID = ""
			}
			p, err := f.service.PrepareDispatch(t.Context(), input, ConfigSnapshot{})
			if len(f.queue.reserveIDs) != 0 || f.uploader.calls != 0 {
				t.Errorf("unsupported push reached reserve or upload: reserve=%d upload=%d", len(f.queue.reserveIDs), f.uploader.calls)
			}
			if f.creator.count != 0 || slices.Contains(f.queue.effects, "submit") || f.mints != 0 {
				t.Errorf("unsupported push reached task creation, submission or mint: tasks=%d effects=%v mints=%d", f.creator.count, f.queue.effects, f.mints)
			}
			if _, statErr := os.Stat(f.path); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("unsupported push reached the admission journal: %v", statErr)
			}
			if p != nil {
				p.FinalizeSession(t.Context())
				t.Error("unsupported push got a prepared handle")
			}
			assertGuardedModeRefusal(t, err, tc.modes)
		})
	}
}

func TestGuardedDispatchAdvertisedPushAndRetainedReplay(t *testing.T) {
	f := newGuardedModeFixture(t, 2, []string{daemonproto.DispatchModePoll, daemonproto.DispatchModePush})
	input := guardedModeInput("remote")
	input.TaskID = ""
	first, err := f.service.Dispatch(t.Context(), input)
	if err != nil || first.Queue.SubmissionOutcome != SubmissionAccepted {
		t.Fatalf("advertised push failed: %+v, %v", first, err)
	}
	if f.creator.count != 1 || len(f.queue.requests) != 1 || f.mints != 1 || !slices.Equal(f.queue.effects, []string{"reserve", "upload", "submit"}) {
		t.Fatalf("advertised push changed effect order or count: tasks=%d requests=%d mints=%d effects=%v", f.creator.count, len(f.queue.requests), f.mints, f.queue.effects)
	}
	request := f.queue.requests[0]
	if request.TaskID != "task" || request.Contract.WorkspaceMode != "tarball" || request.Contract.WorkspaceURI != "fixture://archive" || request.Contract.WorkspaceSHA256 != "success-checksum" || request.Labels[daemonproto.PlacementLabelDispatchMode] != daemonproto.DispatchModePush {
		t.Fatalf("advertised push changed the queued request: %+v", request)
	}
	f.queue.modes = []string{daemonproto.DispatchModePoll}
	// Remove the v1 replay case with "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
	for _, version := range []int{2, 1} {
		f.queue.version = version
		if version == 1 {
			f.queue.modes = nil
		}
		out, err := f.service.Dispatch(t.Context(), input)
		if err != nil || out.RunID != first.RunID || out.Queue.SessionID != first.Queue.SessionID || f.uploader.calls != 1 || len(f.queue.reserveIDs) != 1 || len(f.queue.requests) != 1 || f.mints != 1 {
			t.Fatalf("v%d retained push did not replay without effects: %+v, %v", version, out, err)
		}
	}
}

func TestGuardedDispatchPollWithV1AndV2(t *testing.T) {
	// Remove the v1 poll case with "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
	for _, version := range []int{1, 2} {
		var modes []string
		if version == 2 {
			modes = []string{daemonproto.DispatchModePoll}
		}
		f := newGuardedModeFixture(t, version, modes)
		out, err := f.service.Dispatch(t.Context(), guardedModeInput(""))
		if err != nil || out.Queue.SubmissionOutcome != SubmissionAccepted || len(f.queue.reserveIDs) != 1 || len(f.queue.requests) != 1 || f.uploader.calls != 0 {
			t.Fatalf("v%d poll changed behavior: %+v, %v", version, out, err)
		}
	}
}

func TestGuardedPushModeRefusalRecoversOnlyTheOriginalPreparation(t *testing.T) {
	for _, explicitKey := range []bool{true, false} {
		f := newGuardedModeFixture(t, 2, []string{daemonproto.DispatchModePoll})
		ctx := t.Context()
		input := guardedModeInput("remote")
		old, err := f.service.admissionIdentity("enqueue", pushQueue, "original-key", input.EnqueueInput, ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		store := f.service.journal()
		original := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "original-preparation", ExpectedProviderNamespace: f.queue.receiptProvider().Namespace, Begin: daemonproto.DispatchSessionBegin{
			TaskID: "task", RepoRoot: f.service.deps.ProjectRoot, AgentID: WorkSessionAgentEnqueue, ExecutionSource: "enqueue", Metadata: map[string]string{},
		}}
		raw, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.PrepareSession(ctx, old.Scope, old.Kind, old.Key, old.Digest, raw, f.service.admissionNow()); err != nil {
			t.Fatal(err)
		}
		_, err = f.service.PrepareDispatch(ctx, input, ConfigSnapshot{})
		assertGuardedModeRefusal(t, err, f.queue.modes)
		if len(f.queue.reserveIDs) != 0 {
			t.Fatalf("different key replayed reserve for %v", f.queue.reserveIDs)
		}
		changed := input
		changed.AdmissionKey, changed.Prompt = old.Key, "different payload"
		_, err = f.service.PrepareDispatch(ctx, changed, ConfigSnapshot{})
		assertGuardedModeRefusal(t, err, f.queue.modes)
		if len(f.queue.reserveIDs) != 0 {
			t.Fatalf("changed input replayed reserve for %v", f.queue.reserveIDs)
		}
		input.AdmissionKey = ""
		if explicitKey {
			input.AdmissionKey = old.Key
		}
		_, err = f.service.PrepareDispatch(ctx, input, ConfigSnapshot{})
		assertGuardedModeRefusal(t, err, f.queue.modes)
		if !slices.Equal(f.queue.reserveIDs, []string{original.PreparationID}) || f.uploader.calls != 0 || f.mints != 0 {
			t.Fatalf("retry did not recover just the original preparation: %v", f.queue.reserveIDs)
		}
		_, phase, err := store.PreparationRelease(ctx, original.PreparationID)
		if err != nil || phase != "released" {
			t.Fatalf("original preparation phase = %q, %v", phase, err)
		}
		pending, err := store.UnfinishedPreparations(ctx, old.Scope, old.Kind, old.Key, original.Begin.TaskID, original.Begin.RepoRoot)
		if err != nil || len(pending) != 0 {
			t.Fatalf("unexpected unfinished preparation after refusal: %v, %v", pending, err)
		}
		db, err := sql.Open("sqlite", f.path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var preparations, admissions int
		err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM dispatch_preparations), (SELECT count(*) FROM dispatch_admissions)`).Scan(&preparations, &admissions)
		if err != nil || preparations != 1 || admissions != 0 {
			t.Fatalf("recovery left unexpected journal rows: preparations=%d admissions=%d err=%v", preparations, admissions, err)
		}
	}
}
