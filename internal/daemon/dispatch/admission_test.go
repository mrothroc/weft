package dispatch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

type admissionSessions struct {
	count     atomic.Int32
	barrier   *sync.WaitGroup
	mu        sync.Mutex
	abandoned []string
}

func (s *admissionSessions) BeginWorkSession(_ context.Context, _ WorkSessionBegin) (*WorkSessionRecord, error) {
	id := fmt.Sprintf("session-%d", s.count.Add(1))
	if s.barrier != nil {
		s.barrier.Done()
		s.barrier.Wait()
	}
	return &WorkSessionRecord{ID: id}, nil
}
func (s *admissionSessions) EndWorkSession(_ context.Context, id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.abandoned = append(s.abandoned, id+":"+status)
	return nil
}

type admissionQueue struct {
	sessions WorkSessionBeginner
	receipts *receiptprovider.Provider
	mu       sync.Mutex
	requests []EnqueueRequest
}

func (q *admissionQueue) SubmitTask(_ context.Context, r EnqueueRequest) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.requests = append(q.requests, r)
	return nil
}

func TestAdmissionConcurrentPrepareOneMintOneDurableRecord(t *testing.T) {
	const n = 8
	journalPath := filepath.Join(t.TempDir(), "daemon.db")
	journal := admissionstore.New(journalPath)
	var mint atomic.Int32
	sessions := &admissionSessions{}
	queue := &admissionQueue{sessions: sessions}
	barrierCtx, stopBarrier := context.WithTimeout(t.Context(), 10*time.Second)
	defer stopBarrier()
	entered, release := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	now := func() time.Time {
		if sessions.count.Load() > 0 && paused.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-release:
			case <-barrierCtx.Done():
			}
		}
		return time.Now()
	}
	deps := Deps{ProcessResolver: fixtureresolver.New(t), Now: now, ProjectRoot: t.TempDir(), AdmissionJournal: journal, AdmissionScope: "pinned-owner", WorkSessionBeginner: sessions, Enqueuer: queue, MintRunID: func() string { mint.Add(1); return "winner-run" }}
	input := EnqueueInput{TaskID: "subject", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "one-operation"}
	var wg sync.WaitGroup
	results := make(chan *PreparedEnqueue, n)
	errs := make(chan error, n)
	leaderDone := make(chan struct{})
	launch := func(leader bool) {
		if !leader {
			wg.Add(1)
		}
		go func() {
			if leader {
				defer close(leaderDone)
			} else {
				defer wg.Done()
			}
			p, err := NewService(deps).PrepareEnqueue(barrierCtx, input, ConfigSnapshot{})
			if err != nil {
				errs <- err
				return
			}
			results <- p
		}()
	}
	launch(true)
	// Exclusive preliminary ownership (AC8): hold the winner after reserve, before publication, while every competitor attempts preparation.
	select {
	case <-entered:
	case <-barrierCtx.Done():
		t.Fatal("winner never reached reserved preparation")
	}
	for range n - 1 {
		launch(false)
	}
	followersDone := make(chan struct{})
	go func() { wg.Wait(); close(followersDone) }()
	// Exclusive preliminary ownership (AC8): every competitor must refuse while the unpublished owner is live.
	select {
	case <-followersDone:
	case <-barrierCtx.Done():
		t.Fatal("competing preparers did not return under live ownership")
	}
	unblock()
	// Exclusive preliminary ownership (AC8): releasing the barrier permits only the original winner to publish.
	select {
	case <-leaderDone:
	case <-barrierCtx.Done():
		t.Fatal("winner did not publish after competitors refused")
	}

	close(results)
	close(errs)
	busy := 0
	for err := range errs {
		// Exclusive preliminary ownership (AC8): a live unpublished owner makes competing preparers return the typed busy refusal.
		if !errors.Is(err, admissionstore.ErrPreparationBusy) {
			t.Error(err)
		} else {
			busy++
		}
	}
	if t.Failed() {
		return
	}
	prepared := make([]*PreparedEnqueue, 0, n)
	for p := range results {
		prepared = append(prepared, p)
	}
	for range busy {
		p, e := NewService(deps).PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
		if e != nil {
			t.Fatal(e)
		}
		prepared = append(prepared, p)
	}
	// Exclusive preliminary ownership (AC8): retry busy callers against one published winner, with one owned preliminary session.
	if len(prepared) != n || sessions.count.Load() != 1 || busy != n-1 {
		t.Fatalf("prepared=%d begins=%d", len(prepared), sessions.count.Load())
	}
	accepted := 0
	var winnerSession string
	for _, p := range prepared {
		if p.request.Run.RunID != "winner-run" || !p.request.Run.DispatchedAt.IsZero() {
			t.Fatal("preparation lost identity or prematurely stamped time")
		}
		if winnerSession == "" {
			winnerSession = p.outcome.SessionID
		}
		if p.outcome.SessionID != winnerSession {
			t.Fatal("concurrent replay lost winning frozen session")
		}
		if _, err := p.Submit(t.Context()); err == nil {
			accepted++
		}
		p.FinalizeSession(t.Context())
	}
	if mint.Load() != 1 || accepted != n || len(queue.requests) != 1 {
		t.Fatalf("mints=%d submit owners=%d requests=%d", mint.Load(), accepted, len(queue.requests))
	}
	// Replays preserve frozen identity without another provider request.
	for _, request := range queue.requests[1:] {
		if !reflect.DeepEqual(request, queue.requests[0]) {
			t.Fatal("concurrent replay changed the frozen provider request")
		}
	}
	if len(sessions.abandoned) != 0 {
		t.Fatalf("unused preliminary sessions=%v", sessions.abandoned)
	}
	for _, id := range sessions.abandoned {
		if id == winnerSession+":"+WorkSessionStatusAbandoned {
			t.Fatal("loser abandoned winner session")
		}
	}
	identity, err := NewService(deps).admissionIdentity("enqueue", "remote", input.AdmissionKey, input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := journal.Lookup(t.Context(), identity.Scope, identity.Kind, identity.Key, identity.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if r.Run.RunID != "winner-run" || r.SessionRef != winnerSession || r.Run.DispatchedAt.IsZero() {
		t.Fatalf("durable winner=%+v", r)
	}
	db, err := sql.Open("sqlite", journalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM dispatch_admissions`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("durable record count=%d err=%v", count, err)
	}
	sessions.barrier = nil
	replay, err := NewService(deps).PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	// Exclusive preliminary ownership (AC8): restart replay preserves the one reserved winner without another Begin or mint.
	if sessions.count.Load() != 1 || mint.Load() != 1 || replay.request.Run.RunID != r.Run.RunID {
		t.Fatal("restart replay opened session or minted")
	}
	if _, err := replay.Submit(t.Context()); err != nil {
		t.Fatalf("replay refusal=%v", err)
	}
	replay.FinalizeSession(t.Context())
	if len(queue.requests) != 1 || len(sessions.abandoned) != 0 {
		t.Fatal("restart replay changed request identity or session ownership")
	}
}
func TestAdmissionConflictRefusesBeforeSessionAndMint(t *testing.T) {
	sessions := new(admissionSessions)
	var mints int
	queue := &admissionQueue{sessions: sessions}
	s := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: queue, WorkSessionBeginner: sessions, MintRunID: func() string { mints++; return "run" }})
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "initial", Executor: "engine", AdmissionKey: "key"}
	p, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	input.Prompt = "changed"
	if _, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{}); !errors.Is(err, admissionstore.ErrConflict) {
		t.Fatalf("conflict=%v", err)
	}
	if sessions.count.Load() != 1 || mints != 1 {
		t.Fatalf("conflict effects: sessions=%d mints=%d", sessions.count.Load(), mints)
	}
}
func TestAdmissionTimestampAndFrozenReplay(t *testing.T) {
	when := time.Date(2026, 10, 12, 1, 2, 3, 456, time.UTC)
	queue := new(admissionQueue)
	deps := Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: queue, Now: func() time.Time { return when }}
	s := NewService(deps)
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "frozen", Executor: "engine", AdmissionKey: "key", ProviderOptions: map[string]string{"b": "2", "a": "1"}}
	p, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	if !p.request.Run.DispatchedAt.IsZero() {
		t.Fatal("preparation stamped time")
	}
	when = when.Add(time.Hour)
	out, err := p.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !out.DispatchedAt.Equal(when) || !queue.requests[0].Run.DispatchedAt.Equal(when) || out.AdmissionKey != input.AdmissionKey || out.RunID == input.TaskID {
		t.Fatal("submission lost timestamp/key/independent identity")
	}
	when = when.Add(time.Hour)
	input.ProviderOptions = map[string]string{"a": "1", "b": "2"}
	replay, err := NewService(deps).PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if replay.request.Run != p.request.Run || string(replay.request.TaskSpec) != string(p.request.TaskSpec) {
		t.Fatal("reopen changed admission snapshot")
	}
	replay.FinalizeSession(t.Context())
}
func TestAdmissionBindingLatchPrecedesReplayAndSubmission(t *testing.T) {
	queue := new(admissionQueue)
	var latch error
	s := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: queue, ValidateBindings: func(string) error { return latch }})
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "key"}
	p, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	latch = errors.New("owner changed: restart required")
	if _, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{}); !errors.Is(err, latch) {
		t.Fatalf("replay masked latch: %v", err)
	}
	if _, err := p.Submit(t.Context()); !errors.Is(err, latch) || len(queue.requests) != 0 {
		t.Fatalf("submission masked latch: %v", err)
	}
}

func TestAdmissionConcurrentSubmitKeepsSingleOwner(t *testing.T) {
	queue := new(admissionQueue)
	svc := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: queue})
	p, err := svc.PrepareEnqueue(t.Context(), EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine"}, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	const n = 8
	var wg sync.WaitGroup
	var successes atomic.Int32
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.Submit(t.Context()); err == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 || len(queue.requests) != 1 {
		t.Fatalf("concurrent Submit changed C1 ownership: successes=%d requests=%d", successes.Load(), len(queue.requests))
	}
}

func TestPreparedCreatorStampGuardsHold(t *testing.T) {
	for _, mode := range []string{"retired", "shared"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "daemon.db")
			q := new(admissionQueue)
			sessions := new(admissionSessions)
			d := Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, AdmissionJournal: admissionstore.New(path), Enqueuer: q, WorkSessionBeginner: sessions}
			p, e := NewService(d).PrepareEnqueue(t.Context(), EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "key"}, ConfigSnapshot{})
			if e != nil {
				t.Fatal(e)
			}
			db, e := sql.Open("sqlite", path)
			if e != nil {
				t.Fatal(e)
			}
			defer func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			}()
			if mode == "retired" {
				key := fmt.Sprintf("retired_session:v1:%x", sha256.Sum256([]byte(p.admission.SessionRef)))
				_, e = db.Exec("INSERT INTO _dispatch_admission_meta(key,value) VALUES(?,?)", key, "old-run")
			} else {
				_, e = db.Exec("INSERT INTO dispatch_admissions SELECT authority_scope,'other-key',operation_kind,input_digest,'other-provider','other-run',predecessor_run_id,placement,dispatched_at,frozen_request,session_ref FROM dispatch_admissions WHERE run_id=?", p.admission.Run.RunID)
			}
			if e != nil {
				t.Fatal(e)
			}
			out, e := p.Submit(t.Context())
			p.FinalizeSession(t.Context())
			if e == nil || len(q.requests) != 0 || len(sessions.abandoned) != 0 {
				t.Fatalf("unsafe Stamp failure cleanup: out=%+v error=%v requests=%d abandoned=%v", out, e, len(q.requests), sessions.abandoned)
			}
		})
	}
}

type retirementMismatchQueue struct {
	admissionQueue
	beforeReject func() error
	cause        error
}

func (q *retirementMismatchQueue) ValidateRunContract(context.Context) error { return nil }

func (q *retirementMismatchQueue) SubmitTask(context.Context, EnqueueRequest) error {
	if err := q.beforeReject(); err != nil {
		return err
	}
	return &SubmissionError{Disposition: SubmissionRejected, Cause: q.cause}
}

func TestRejectedAdmissionRetirementMismatchIsReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	sessions := new(admissionSessions)
	rejection := errors.New("definite provider rejection")
	queue := &retirementMismatchQueue{admissionQueue: admissionQueue{sessions: sessions}, cause: rejection}
	svc := NewService(Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), AdmissionJournal: admissionstore.New(path), Enqueuer: queue, WorkSessionBeginner: sessions})
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "key"}
	p, err := svc.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	queue.beforeReject = func() error {
		// Simulate a changed binding after Stamp, before rejection compensation.
		_, err := db.Exec("UPDATE dispatch_admissions SET run_id=? WHERE authority_scope=? AND operation_key=? AND run_id=?", "replacement-run", p.admission.Scope, p.admission.Key, p.admission.Run.RunID)
		return err
	}
	out, err := p.Submit(t.Context())
	p.FinalizeSession(t.Context())
	if !errors.Is(err, admissionstore.ErrAdmissionRetirementMismatch) {
		t.Fatalf("retirement mismatch silently discarded: outcome=%+v error=%v", out, err)
	}
	if !errors.Is(err, rejection) || out.Status != "submission_unknown" || out.SubmissionOutcome != SubmissionUnknown {
		t.Fatalf("lost definite rejection: outcome=%+v error=%v", out, err)
	}
	for _, identity := range []string{fmt.Sprintf("scope=%q", p.admission.Scope), fmt.Sprintf("key=%q", p.admission.Key), fmt.Sprintf("run_id=%q", p.admission.Run.RunID)} {
		if !strings.Contains(err.Error(), identity) || !strings.Contains(out.SubmissionError, identity) {
			t.Fatalf("missing retirement identity %q: outcome=%+v error=%v", identity, out, err)
		}
	}
	var run string
	if err := db.QueryRow("SELECT run_id FROM dispatch_admissions WHERE authority_scope=? AND operation_key=?", p.admission.Scope, p.admission.Key).Scan(&run); err != nil || run != "replacement-run" {
		t.Fatalf("mismatched row not retained: run=%q error=%v", run, err)
	}
	replay, err := svc.PrepareEnqueue(t.Context(), input, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = replay.Submit(t.Context())
	replay.FinalizeSession(t.Context())
	if !errors.Is(err, admissionstore.ErrLegacy) || len(sessions.abandoned) != 0 {
		t.Fatalf("mismatched retirement did not fail closed: error=%v abandoned=%v", err, sessions.abandoned)
	}
}

type admissionUploader struct{ calls int }

func (u *admissionUploader) Upload(context.Context, string, string) (*daemonproto.WorkspaceUploadResult, error) {
	u.calls++
	return &daemonproto.WorkspaceUploadResult{ArtifactURI: "artifact://workspace", SHA256: "hash"}, nil
}

func TestPushTargetReplaysLegacyAdmission(t *testing.T) {
	root := t.TempDir()
	journal := admissionstore.New(filepath.Join(root, "daemon.db"))
	queue := new(admissionQueue)
	uploader := new(admissionUploader)
	deps := Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, Enqueuer: queue, WorkspaceUploader: uploader, AdmissionJournal: journal}
	input := EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "initial", Executor: "engine", AdmissionKey: "key", Target: "cloud"}
	cfg := ConfigSnapshot{}
	ctx := t.Context()
	prepared, err := NewService(deps).PrepareEnqueue(ctx, input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(ctx)
	first, err := prepared.Submit(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Compute the pre-change digest independently of the Service.
	legacy := input
	legacy.AdmissionKey = ""
	payload, err := json.Marshal(struct {
		Kind   string
		Input  EnqueueInput
		Config ConfigSnapshot
		Root   string
	}{"enqueue", legacy, cfg, root})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := json.Marshal([]string{deps.AdmissionScope, "cloud", root})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Lookup(ctx, string(scope), "enqueue", input.AdmissionKey, fmt.Sprintf("%x", sha256.Sum256(payload))); err != nil {
		t.Fatalf("legacy admission lookup: %v", err)
	}

	input.Target = "remote"
	replay, err := NewService(deps).PrepareEnqueue(ctx, input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.FinalizeSession(ctx)
	out, err := replay.Submit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if out.RunID != first.RunID || out.Queue != "cloud" || uploader.calls != 1 || len(queue.requests) != 1 {
		t.Fatalf("replay=%+v first=%+v uploads=%d submissions=%d", out, first, uploader.calls, len(queue.requests))
	}
	input.Prompt = "changed"
	if _, err := NewService(deps).PrepareEnqueue(ctx, input, cfg); !errors.Is(err, admissionstore.ErrConflict) {
		t.Fatalf("changed push request error = %v, want admission conflict", err)
	}
}

func TestPushTargetRefusals(t *testing.T) {
	s := NewService(Deps{ProjectRoot: t.TempDir(), LocalEnqueuer: new(admissionQueue)})
	for _, target := range []string{"remote", "cloud"} {
		t.Run(target, func(t *testing.T) {
			input := EnqueueInput{TaskID: "task", Target: target}
			if _, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{}); err == nil || !strings.Contains(err.Error(), "executor is required for target=remote") || strings.Contains(err.Error(), "cloud") {
				t.Errorf("missing executor refusal = %v", err)
			}
			input.Executor = "engine"
			if _, err := s.PrepareEnqueue(t.Context(), input, ConfigSnapshot{}); err == nil || err.Error() != "enqueue unavailable: no remote dispatch provider configured" {
				t.Errorf("missing provider refusal = %v", err)
			}
		})
	}
	esc := &escalation.Escalation{Metadata: map[string]string{"workspace_uri": "artifact://workspace"}}
	_, _, _, err := s.redispatchEnqueuerAndContract(esc, map[string]string{}, &daemonproto.EnqueueContract{})
	if err == nil || err.Error() != "redispatch unavailable: no remote dispatch provider configured" {
		t.Errorf("redispatch missing provider refusal = %v", err)
	}
}

func TestLegacyFlatAdmissionReplayPreservesOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, taskID string
	}{
		{name: "stored task", taskID: "task"},
		{name: "prompt origin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			session := &admissionSessions{}
			queue := &admissionQueue{sessions: session}
			root := t.TempDir()
			s := NewService(Deps{ProjectRoot: root, Enqueuer: queue, WorkSessionBeginner: session})
			input := EnqueueInput{TaskID: tc.taskID, Prompt: "legacy prompt", Executor: "engine", AdmissionKey: "legacy"}
			cfg := ConfigSnapshot{}
			candidate, err := s.admissionIdentity("enqueue", "remote", input.AdmissionKey, input, cfg)
			if err != nil {
				t.Fatal(err)
			}
			begin := WorkSessionBegin{TaskID: "task", RepoRoot: root, AgentID: WorkSessionAgentEnqueue, ExecutionSource: WorkSessionSourceEnqueue}
			// Seed the old flat snapshot through the normal publication journal.
			original, err := withPoolPreparation(s, ctx, candidate, queue, begin, func(sessionID, preparationID string) (*PreparedEnqueue, error) {
				taskSpec, err := schedulerReplacementSession(json.RawMessage(`{"task":{"id":"task"}}`), sessionID)
				if err != nil {
					return nil, err
				}
				p := &PreparedEnqueue{
					service: s, enqueuer: queue, preparationID: preparationID,
					outcome: EnqueueOutcome{TaskID: "task", Status: "enqueued", Queue: "remote", SessionID: sessionID},
					request: EnqueueRequest{
						TaskID: "task", TaskSpec: taskSpec, RequiredEngine: "engine",
						Labels:   map[string]string{daemonproto.PlacementLabelProjectRoot: root},
						Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m", WorkspaceMode: "worktree"},
					},
					routingRoot: root, ownership: &sessionOwnership{},
				}
				return p, s.resolveEnqueue(ctx, candidate, p)
			})
			if err != nil {
				t.Fatal(err)
			}
			p, err := s.PrepareEnqueue(ctx, input, cfg)
			if err != nil {
				t.Fatal(err)
			}
			out, err := p.Submit(ctx)
			p.FinalizeSession(ctx)
			if out.RunID != original.admission.Run.RunID || out.SessionID != original.admission.SessionRef || len(session.abandoned) != 0 {
				t.Fatalf("legacy replay changed identity or session ownership: %+v abandoned=%v", out, session.abandoned)
			}
			if tc.taskID != "" {
				if !errors.Is(err, ErrOccurrenceNeedsRecovery) || out.SubmissionOutcome != SubmissionUnknown || len(queue.requests) != 0 {
					t.Fatalf("pending stored task reached submission: %+v err=%v requests=%d", out, err, len(queue.requests))
				}
			} else if err != nil || out.SubmissionOutcome != SubmissionAccepted || len(queue.requests) != 1 || queue.requests[0].Workflow != nil {
				t.Fatalf("legacy prompt replay lost flat admission: %+v err=%v requests=%d", out, err, len(queue.requests))
			}
		})
	}
}
