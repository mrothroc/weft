package dispatch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

type workspaceOptionsFixture struct {
	options    map[string]string
	calls      int
	firstError error
}

func (f *workspaceOptionsFixture) Upload(context.Context, string, string) (*coreproto.WorkspaceUploadResult, error) {
	f.calls++
	if f.calls == 1 && f.firstError != nil {
		return &coreproto.WorkspaceUploadResult{ArtifactURI: "fixture://failed", SHA256: "failed-checksum", ProviderOptions: map[string]string{"failed_key": "failed-value"}}, f.firstError
	}
	return &coreproto.WorkspaceUploadResult{ArtifactURI: "fixture://archive", SHA256: "success-checksum", ProviderOptions: f.options}, nil
}

func TestEnqueueCallerProviderOptionsRefusedBeforeEffects(t *testing.T) {
	oversized := map[string]string{"private-key": strings.Repeat("x", 16<<10) + "private-value"}
	for _, tc := range []struct {
		name, target, reason string
		options              map[string]string
	}{
		{"non_push_oversized", "", "size", oversized},
		{"push_without_upload_options_oversized", "remote", "size", oversized},
		{"empty_key", "", "shape", map[string]string{"": "private-value"}},
		{"invalid_utf8_key", "", "shape", map[string]string{"private-key\xff": "private-value"}},
		{"invalid_utf8_value", "", "shape", map[string]string{"private-key": "private-value\xff"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "daemon.db")
			sessions := new(admissionSessions)
			queue := &admissionQueue{sessions: sessions}
			uploader := new(workspaceOptionsFixture)
			service := NewService(Deps{
				ProjectRoot: root, Enqueuer: queue, WorkspaceUploader: uploader,
				AdmissionJournal: admissionstore.New(path),
			})
			p, err := service.PrepareEnqueue(t.Context(), EnqueueInput{
				TaskID: "task", Prompt: "payload", Executor: "engine",
				AdmissionKey: "caller-refusal", Target: tc.target, ProviderOptions: tc.options,
			}, ConfigSnapshot{})
			if p != nil {
				p.FinalizeSession(t.Context())
				t.Error("invalid caller options yielded a prepared enqueue")
			}
			var refusal *transport.ProtocolError
			if !errors.As(err, &refusal) || refusal.ErrorCode() != "INVALID_PARAMS" ||
				refusal.ErrorKind() != "provider_options_invalid" || refusal.Details["reason"] != tc.reason {
				t.Errorf("wanted typed caller %s refusal, got %v", tc.reason, err)
			} else if message := refusal.Error(); !strings.Contains(message, "--provider-options") ||
				!strings.Contains(message, "provider_options") || strings.Contains(message, "private-") {
				t.Errorf("caller refusal lacks corrective guidance or exposes options: %q", message)
			}
			if uploader.calls != 0 || sessions.count.Load() != 0 || len(queue.requests) != 0 {
				t.Errorf("invalid caller options reached upload, reservation or queue: %d, %d, %d",
					uploader.calls, sessions.count.Load(), len(queue.requests))
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("invalid caller options reached admission storage: stat error %v", err)
			}
		})
	}
}

func TestEnqueueCallerProviderOptionsAtLimits(t *testing.T) {
	key := func(i int) string { return fmt.Sprintf("%0128d", i) }
	options := make(map[string]string, 64)
	for i := range 64 {
		options[key(i)] = ""
	}
	for i := range 3 {
		options[key(i)] = strings.Repeat("x", 16<<10)
	}
	raw, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	options[key(3)] = strings.Repeat("x", (64<<10)-len(raw))

	for _, tc := range []struct {
		name, target string
		uploads      int
	}{
		{"non_push", "", 0},
		{"push_without_upload_options", "remote", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queue := new(admissionQueue)
			uploader := new(workspaceOptionsFixture)
			service := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: queue, WorkspaceUploader: uploader})
			p, err := service.PrepareDispatch(t.Context(), DispatchInput{
				Placement: "pool",
				EnqueueInput: EnqueueInput{
					TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", Target: tc.target, ProviderOptions: options,
				},
			}, ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer p.FinalizeSession(t.Context())
			if _, err := p.Submit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if uploader.calls != tc.uploads || len(queue.requests) != 1 ||
				!maps.Equal(queue.requests[0].Contract.ProviderOptions, options) {
				t.Fatal("dispatch did not preserve the caller options at the limits")
			}
		})
	}
}

func TestEnqueueCallerProviderOptionsReplayUsesFrozenRequest(t *testing.T) {
	root := t.TempDir()
	journal := admissionstore.New(filepath.Join(root, "daemon.db"))
	queue := new(admissionQueue)
	service := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, AdmissionJournal: journal, Enqueuer: queue})
	input := EnqueueInput{
		TaskID: "task", Prompt: "payload", Executor: "engine", AdmissionKey: "legacy-options",
		ProviderOptions: map[string]string{"caller": strings.Repeat("x", (16<<10)+1)},
	}
	cfg := ConfigSnapshot{}
	identity, err := service.admissionIdentity("enqueue", "remote", input.AdmissionKey, input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	request := EnqueueRequest{
		TaskID: input.TaskID, RequiredEngine: input.Executor,
		Contract: coreproto.EnqueueContract{ExecutionTimeout: "30m", ProviderOptions: input.ProviderOptions},
	}
	identity.FrozenRequest, err = json.Marshal(enqueueAdmissionSnapshot{Request: request})
	if err != nil {
		t.Fatal(err)
	}
	identity.SessionRef = "legacy-session"
	record, _, err := journal.Resolve(t.Context(), identity, func() string { return "legacy-run" })
	if err != nil {
		t.Fatal(err)
	}

	p, err := service.PrepareEnqueue(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	request.Run, request.AdmissionKey = record.Run, record.ProviderAdmissionKey
	want, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(p.request)
	if err != nil {
		t.Fatal(err)
	}
	if !p.replay || !bytes.Equal(got, want) || len(queue.requests) != 0 {
		t.Fatal("replay changed the frozen request or submitted work during preparation")
	}
}

func checkWorkspaceOptionsRefusal(t *testing.T, uploader, caller map[string]string, reason string) {
	t.Helper()
	root := t.TempDir()
	journal := admissionstore.New(filepath.Join(root, "daemon.db"))
	sessions := &admissionSessions{}
	queue := &admissionQueue{sessions: sessions}
	fixture := &workspaceOptionsFixture{options: uploader}
	s := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, Enqueuer: queue, WorkspaceUploader: fixture, AdmissionJournal: journal})
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "upload-refusal", Target: "remote", ProviderOptions: caller}
	p, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if p != nil {
		p.FinalizeSession(t.Context())
	}
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorCode() != "INVALID_PARAMS" || refusal.ErrorKind() != "workspace_upload_options_invalid" || refusal.Details["reason"] != reason {
		t.Fatalf("wanted typed %s refusal, got %v", reason, err)
	}
	if fixture.calls != 1 || p != nil || len(queue.requests) != 0 || len(sessions.abandoned) != 1 {
		t.Fatal("refusal retried upload, submitted work, or failed to release the reservation")
	}
	identity, err := s.admissionIdentity("enqueue", pushQueue, input.AdmissionKey, input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Lookup(t.Context(), identity.Scope, identity.Kind, identity.Key, identity.Digest); !errors.Is(err, admissionstore.ErrNotFound) {
		t.Fatalf("invalid workspace reached admission publication: %v", err)
	}
}

func TestWorkspaceUploadRejectsHostOwnedProviderOption(t *testing.T) {
	for _, key := range []string{"workspace_sha256", "WORKSPACE_SHA256", "placement", "gate_names", "run_id", "project_root", "object_path", "session_id", "provider_options"} {
		t.Run(key, func(t *testing.T) {
			checkWorkspaceOptionsRefusal(t, map[string]string{key: "private-value"}, nil, "reserved_key")
		})
	}
}

func TestWorkspaceUploadProviderOptionsMerge(t *testing.T) {
	t.Run("disjoint", func(t *testing.T) {
		caller := map[string]string{"caller": "from caller"}
		options := map[string]string{"upload": "from uploader"}
		queue := new(admissionQueue)
		s := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: queue, WorkspaceUploader: &workspaceOptionsFixture{options: options}})
		p, err := s.PrepareEnqueue(t.Context(), EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", Target: "remote", ProviderOptions: caller}, ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		defer p.FinalizeSession(t.Context())
		caller["caller"] = "modified"
		options["upload"] = "modified"
		if _, err := p.Submit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(queue.requests) != 1 || !maps.Equal(queue.requests[0].Contract.ProviderOptions, map[string]string{"caller": "from caller", "upload": "from uploader"}) ||
			queue.requests[0].Contract.WorkspaceSHA256 != "success-checksum" || queue.requests[0].Run.Placement != "pool" {
			t.Fatal("disjoint maps or typed fields changed before enqueue")
		}
	})
	for _, tc := range []struct{ name, uploadKey, uploadValue string }{
		{"exact", "overlap", "uploader"},
		{"folded", "OVERLAP", "uploader"},
		{"equal_value", "overlap", "caller"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkWorkspaceOptionsRefusal(t, map[string]string{tc.uploadKey: tc.uploadValue}, map[string]string{"overlap": "caller"}, "caller_collision")
		})
	}
}

func TestWorkspaceUploadProviderOptionsMergedLimit(t *testing.T) {
	value := strings.Repeat("&", 4000)
	checkWorkspaceOptionsRefusal(t,
		map[string]string{"a": value, "b": value},
		map[string]string{"c": value},
		"size")
}

type workspaceOptionsQueue struct {
	*admissionQueue
	before func(hostproto.EnqueueParams) error
}

func (q workspaceOptionsQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	if err := q.before(p); err != nil {
		return hostproto.EnqueueResult{}, err
	}
	return q.admissionQueue.SubmitGuarded(ctx, p)
}

func TestWorkspaceUploadOptionsReplayUsesFrozenContract(t *testing.T) {
	root := t.TempDir()
	journalPath := filepath.Join(root, "daemon.db")
	journal := admissionstore.New(journalPath)
	db, err := sql.Open("sqlite", journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	options := map[string]string{"upload": "original"}
	uploader := &workspaceOptionsFixture{options: options, firstError: NewRetryableUploadError("private-retry-value", true, true)}
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", Target: "remote", AdmissionKey: "retry"}
	deps := Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, WorkspaceUploader: uploader, AdmissionJournal: journal}
	cfg := ConfigSnapshot{}
	ctx := t.Context()
	var body json.RawMessage
	var digest string
	calls := 0
	identity, err := NewService(deps).admissionIdentity("enqueue", pushQueue, input.AdmissionKey, input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	queue := workspaceOptionsQueue{admissionQueue: new(admissionQueue), before: func(params hostproto.EnqueueParams) error {
		calls++
		record, err := journal.Lookup(ctx, identity.Scope, identity.Kind, identity.Key, identity.Digest)
		if err != nil {
			t.Fatal(err)
		}
		var snapshot enqueueAdmissionSnapshot
		if err = json.Unmarshal(record.FrozenRequest, &snapshot); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(snapshot.Request.Contract.ProviderOptions, map[string]string{"upload": "original"}) || snapshot.Request.Contract.WorkspaceSHA256 != "success-checksum" || snapshot.Request.Contract.WorkspaceURI != "fixture://archive" {
			t.Fatal("frozen admission is missing the successful upload tuple before submission")
		}
		submission, err := journal.ReadSubmission(ctx, record)
		if err != nil || !bytes.Equal(submission.Request, params.Request) {
			t.Fatal("queue call preceded durable request recording")
		}
		var pending int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_enqueue_attempts WHERE run_id=? AND outcome='pending'", record.Run.RunID).Scan(&pending); err != nil || pending != 1 {
			t.Fatalf("queue call preceded durable invocation intent: count=%d err=%v", pending, err)
		}
		if calls == 1 {
			body, digest = bytes.Clone(params.Request), params.RequestDigest
			return &SubmissionError{Disposition: SubmissionUnknown, Cause: errors.New("fixture missed first submission")}
		}
		if !bytes.Equal(body, params.Request) || digest != params.RequestDigest {
			t.Fatal("resend changed the frozen upload body or digest")
		}
		return nil
	}}
	deps.Enqueuer = queue
	submit := func() (EnqueueOutcome, error) {
		t.Helper()
		p, err := NewService(deps).PrepareEnqueue(ctx, input, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer p.FinalizeSession(ctx)
		return p.Submit(ctx)
	}
	first, err := submit()
	if err == nil || first.SubmissionOutcome != SubmissionUnknown || uploader.calls != 2 {
		t.Fatalf("fixture failed to produce retry and uncertainty: %v", err)
	}
	options["upload"] = "different archive options"
	second, err := submit()
	if err != nil || first.RunID != second.RunID || !first.DispatchedAt.Equal(second.DispatchedAt) || calls != 2 || uploader.calls != 2 {
		t.Fatalf("resend did not retain admission and upload identity: %v", err)
	}
	if _, err = submit(); err != nil || calls != 2 || uploader.calls != 2 {
		t.Fatalf("accepted replay performed another upload or submission: %v", err)
	}
}

func TestWorkspaceUploadRetryDiagnosticsOmitOptions(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	uploader := &workspaceOptionsFixture{firstError: NewRetryableUploadError("private-key private-value", true, false)}
	if _, err := UploadWithRetry(t.Context(), uploader, "task", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if uploader.calls != 2 || !strings.Contains(logs.String(), "retrying after backoff") || strings.Contains(logs.String(), "private-") {
		t.Fatal("upload retry log missing or exposed private option content")
	}
}

func TestWorkspaceUploadFailureOmitsProviderDiagnostics(t *testing.T) {
	uploader := &workspaceOptionsFixture{firstError: errors.New("private-key private-value")}
	s := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: new(admissionQueue), WorkspaceUploader: uploader})
	prepared, err := s.PrepareEnqueue(t.Context(), EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", Target: "remote"}, ConfigSnapshot{})
	if prepared != nil || err == nil || strings.Contains(err.Error(), "private-") || uploader.calls != 1 {
		t.Fatal("workspace upload refusal missing, leaked content, or was retried")
	}
}
