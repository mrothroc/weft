package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/taskevents"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type collaborators struct {
	sessionGenerations map[string]int
	receipts           *receiptprovider.Provider
	mu                 sync.Mutex
	effects            []string
	fail               string
	requests           []dispatch.EnqueueRequest
	ends               []string
	now                time.Time
	onSubscribe        func()
	onResolve          func()
}

func (c *collaborators) effect(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.effects = append(c.effects, name)
	if c.fail == "panic-submit" && name == "submit" {
		panic("injected submission panic")
	}
	if c.fail == name {
		return fmt.Errorf("injected %s failure", name)
	}
	return nil
}
func (c *collaborators) BeginWorkSession(_ context.Context, p dispatch.WorkSessionBegin) (*dispatch.WorkSessionRecord, error) {
	if err := c.effect("begin"); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionGenerations == nil {
		c.sessionGenerations = map[string]int{}
	}
	c.sessionGenerations[p.TaskID]++
	id := "session-" + p.TaskID
	if c.sessionGenerations[p.TaskID] > 1 {
		id = fmt.Sprintf("%s-%d", id, c.sessionGenerations[p.TaskID])
	}
	return &dispatch.WorkSessionRecord{ID: id}, nil
}
func (c *collaborators) EndWorkSession(ctx context.Context, id, status string) error {
	if ctx.Err() != nil {
		return errors.New("cleanup context was cancelled")
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("cleanup context has no bound")
	}
	c.mu.Lock()
	c.ends = append(c.ends, id+":"+status)
	c.mu.Unlock()
	return c.effect("end")
}
func (c *collaborators) Hydrate(_ context.Context, a map[string]any) (*executor.Quest, error) {
	if err := c.effect("hydrate"); err != nil {
		return nil, err
	}
	return &executor.Quest{Task: executor.TaskIdentity{ID: a["task_id"].(string)}}, nil
}
func (c *collaborators) SubmitTask(_ context.Context, r dispatch.EnqueueRequest) error {
	c.mu.Lock()
	c.requests = append(c.requests, r)
	c.mu.Unlock()
	return c.effect("submit")
}
func (c *collaborators) Get(_ context.Context, id string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: id, Status: "paused"}, c.effect("get")
}
func (c *collaborators) EscalatedState() string { return "paused" }
func (c *collaborators) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "simple-pipeline", c.effect("workflow")
}
func (c *collaborators) ReopenForRedispatch(context.Context, string, string, string) error {
	return c.effect("reopen")
}
func (c *collaborators) RestoreEscalated(context.Context, string, string) error {
	return c.effect("restore")
}
func (c *collaborators) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	pending := []*escalation.Escalation{{ID: "pause", TaskID: "task", ExecutorName: "engine", Metadata: map[string]string{}}}
	for i := 0; i < 24; i++ {
		pending = append(pending, &escalation.Escalation{ID: fmt.Sprintf("pause-%d", i), TaskID: fmt.Sprintf("task-%d", i), ExecutorName: "engine", Metadata: map[string]string{}})
	}
	return pending, c.effect("pending")
}
func (c *collaborators) ResolveEscalation(context.Context, string, string, string) (*escalation.Escalation, error) {
	if c.onResolve != nil {
		c.onResolve()
	}
	return nil, c.effect("resolve")
}
func (c *collaborators) ProviderName() string { return "provider" }
func (c *collaborators) LastConsumerPulse(context.Context, string) (daemonproto.WorkerLivenessResult, error) {
	return daemonproto.WorkerLivenessResult{Found: true, LastSeen: &c.now}, c.effect("pulse")
}
func (c *collaborators) Subscribe(string) {
	_ = c.effect("subscribe")
	if c.onSubscribe != nil {
		c.onSubscribe()
	}
}
func (c *collaborators) Events() <-chan taskevents.Event { return nil }
func (c *collaborators) Upload(context.Context, string, string) (*coreproto.WorkspaceUploadResult, error) {
	return &coreproto.WorkspaceUploadResult{ArtifactURI: "artifact"}, c.effect("upload")
}

func newService(t *testing.T) (*dispatch.Service, *collaborators) {
	t.Helper()
	return newServiceWithJournal(t, filepath.Join(t.TempDir(), "daemon.db"))
}

// contendedJournalBusyTimeout is the store busy wait for tests that hold the
// journal lock on purpose. Production keeps its 5000 ms default; the shorter
// bound only shortens how long the deliberate contention is waited out.
const contendedJournalBusyTimeout = 50 * time.Millisecond

// shrinkDispatchCleanupGrace shortens the detached dispatch-cleanup / effect
// grace for a test that would otherwise wait out the production five seconds.
// The test still crosses the shortened boundary, so the outcome class it
// asserts is unchanged; only the wait shrinks.
func shrinkDispatchCleanupGrace(t *testing.T) {
	t.Helper()
	t.Cleanup(dispatch.SetDispatchCleanupGraceForTest(time.Second))
}

// newServiceWithJournal is newService over a caller-chosen journal path, for
// tests that observe or contend for the journal itself.
func newServiceWithJournal(t *testing.T, journalPath string) (*dispatch.Service, *collaborators) {
	t.Helper()
	return newServiceWithJournalEnqueuer(t, journalPath, func(c *collaborators) dispatch.TaskEnqueuer { return c })
}

// newContendedServiceWithJournal is newServiceWithJournal for a test that holds
// the journal write lock and waits out a bounded busy refusal.
func newContendedServiceWithJournal(t *testing.T, journalPath string) (*dispatch.Service, *collaborators) {
	t.Helper()
	return newContendedServiceWithJournalEnqueuer(t, journalPath, func(c *collaborators) dispatch.TaskEnqueuer { return c })
}

// newServiceWithJournalEnqueuer is newServiceWithJournal with the task
// enqueuer built from the collaborators, for tests that observe the provider.
func newServiceWithJournalEnqueuer(t *testing.T, journalPath string, enqueuer func(*collaborators) dispatch.TaskEnqueuer) (*dispatch.Service, *collaborators) {
	t.Helper()
	return newServiceWithJournalStore(t, admissionstore.New(journalPath), journalPath, enqueuer)
}

// newContendedServiceWithJournalEnqueuer builds the same service over a journal
// with the test-only short busy timeout.
func newContendedServiceWithJournalEnqueuer(t *testing.T, journalPath string, enqueuer func(*collaborators) dispatch.TaskEnqueuer) (*dispatch.Service, *collaborators) {
	t.Helper()
	return newServiceWithJournalStore(t, admissionstore.NewWithBusyTimeoutForTest(journalPath, contendedJournalBusyTimeout), journalPath, enqueuer)
}

func newServiceWithJournalStore(t *testing.T, journal *admissionstore.Store, journalPath string, enqueuer func(*collaborators) dispatch.TaskEnqueuer) (*dispatch.Service, *collaborators) {
	t.Helper()
	c := &collaborators{now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	provider := process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML})
	resolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), provider)
	if err != nil {
		t.Fatal(err)
	}
	return dispatch.NewService(dispatch.Deps{AdmissionJournal: journal, Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c}, PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}, Enqueuer: enqueuer(c), WorkSessionBeginner: c, WorkspaceUploader: c, ProcessResolver: resolver, EscalationProvider: &receiptprovider.Escalations{Source: c, Path: journalPath}, EventSubscriber: c, ConsumerLiveness: c, Liveness: consumerliveness.Policy{Now: func() time.Time { return c.now }}, ProjectRoot: t.TempDir()}), c
}

// Both public prepared types are exercised through their typed Submit APIs.
func prepare(t *testing.T, s *dispatch.Service, redispatch bool) (func(context.Context) error, func(context.Context), error) {
	t.Helper()
	if redispatch {
		p, err := s.PrepareRedispatch(context.Background(), dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{})
		if err != nil {
			return nil, nil, err
		}
		return func(ctx context.Context) error { _, err := p.Submit(ctx); return err }, p.FinalizeSession, nil
	}
	p, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: "task", Target: "cloud", Executor: "engine"}, dispatch.ConfigSnapshot{})
	if err != nil {
		return nil, nil, err
	}
	return func(ctx context.Context) error { _, err := p.Submit(ctx); return err }, p.FinalizeSession, nil
}
func requireEffects(t *testing.T, c *collaborators, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(c.effects, want) {
		t.Fatalf("effects=%v want=%v", c.effects, want)
	}
}

func TestPrepareFailureCleanup(t *testing.T) {
	for _, operation := range []string{"enqueue", "redispatch"} {
		t.Run(operation, func(t *testing.T) {
			s, c := newService(t)
			_ = requirePreparationError(t, operation, c, s)
			if !reflect.DeepEqual(c.ends, []string{"session-task:abandoned"}) {
				t.Fatalf("EndWorkSession calls = %v, want [session-task:abandoned]", c.ends)
			}
			if operation == "redispatch" {
				requireEffects(t, c, "get", "pending", "workflow", "pulse", "begin", "hydrate", "end")
			} else {
				requireEffects(t, c, "get", "workflow", "begin", "hydrate", "upload", "end")
			}
		})
	}
}

func TestPrepareCancellationAfterReserveEndsFreshSession(t *testing.T) {
	for _, operation := range []string{"enqueue", "redispatch"} {
		t.Run(operation, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, q := newPreparationProbeService(t)
			var request coreproto.WorkSessionReserveParams
			q.beforeReserve = func(_ context.Context, p coreproto.WorkSessionReserveParams) { request = p }
			q.provider.Hooks.After = func(_ context.Context, method string) error {
				if method == coreproto.MethodWorkSessionReserve {
					cancel()
				}
				return nil
			}

			if err := failedPreparation(t, ctx, s, operation); !errors.Is(err, context.Canceled) {
				t.Fatalf("preparation error = %v, want cancellation after reserve", err)
			}
			if !reflect.DeepEqual(q.ends, []string{"session-task:abandoned"}) {
				t.Fatalf("EndWorkSession calls = %q after reserve acknowledgment, want [session-task:abandoned]", q.ends)
			}
			if operation == "redispatch" {
				requireEffects(t, q.collaborators, "get", "pending", "workflow", "pulse", "begin", "end")
			} else {
				requireEffects(t, q.collaborators, "get", "workflow", "begin", "end")
			}
			for range 2 {
				grant, err := q.provider.Reserve(t.Context(), request)
				if err != nil || grant.State != "released" || grant.SessionID != "session-task" {
					t.Fatalf("replayed reserve session/state = %q/%q, error = %v", grant.SessionID, grant.State, err)
				}
			}
			if len(q.ends) != 1 || q.begins("task") != 1 {
				t.Fatalf("reserve replay changed effects: begins=%d ends=%v", q.begins("task"), q.ends)
			}
		})
	}
}

func TestPrepareAC3RefusesCompetingReservationWithoutEndingSession(t *testing.T) {
	for _, operation := range []string{"enqueue", "redispatch"} {
		t.Run(operation, func(t *testing.T) {
			s, q := newPreparationProbeService(t)
			var peer coreproto.WorkSessionReserveParams
			var original coreproto.WorkSessionReserveResult
			q.beforeReserve = func(ctx context.Context, p coreproto.WorkSessionReserveParams) {
				peer = p
				peer.PreparationID = "peer-preparation"
				var err error
				original, err = q.provider.Reserve(ctx, peer)
				if err != nil {
					t.Fatalf("seed competing reservation: %v", err)
				}
			}

			err := failedPreparation(t, t.Context(), s, operation)
			requirePreparationRefusal(t, err, coreproto.ErrorKindSessionReserved)
			if len(q.ends) != 0 || q.begins("task") != 1 {
				t.Fatalf("rival reservation changed session effects: begins=%d ends=%v", q.begins("task"), q.ends)
			}
			if operation == "redispatch" {
				requireEffects(t, q.collaborators, "get", "pending", "workflow", "pulse", "begin")
			} else {
				requireEffects(t, q.collaborators, "get", "workflow", "begin")
			}
			grant, err := q.provider.Reserve(t.Context(), peer)
			if err != nil || grant.State != "reserved" || !reflect.DeepEqual(grant, original) {
				t.Fatalf("rival reservation did not survive: state=%q error=%v", grant.State, err)
			}
		})
	}
}

func TestPrepareAC3FailurePreservesProviderBoundSession(t *testing.T) {
	for _, operation := range []string{"enqueue", "redispatch"} {
		t.Run(operation, func(t *testing.T) {
			s, q := newPreparationProbeService(t)
			var request coreproto.WorkSessionReserveParams
			var opened coreproto.DispatchLifecycleOpenResult
			q.beforeReserve = func(_ context.Context, p coreproto.WorkSessionReserveParams) { request = p }
			q.beforeRelease = func(ctx context.Context, p coreproto.WorkSessionReleaseParams) {
				binding := coreproto.DispatchLifecycleBinding{
					AuthorityID: "peer-authority", Scope: "peer-scope", AdmissionKey: "peer-key", ProviderAdmissionKey: "peer-provider-key",
					RunID: "peer-run", InputDigest: strings.Repeat("a", 64), TaskID: request.Begin.TaskID,
					EscalationID: request.Begin.Metadata["escalation_id"], SessionID: p.SessionID, PreparationID: p.PreparationID, RepoRoot: request.Begin.RepoRoot,
				}
				var err error
				opened, err = q.provider.Open(ctx, coreproto.DispatchLifecycleOpenParams{
					Version: 1, Binding: binding, Generation: "1", ClaimID: "peer-claim", OwnershipToken: p.OwnershipToken, ExpectedProviderNamespace: p.ExpectedProviderNamespace,
				})
				if err != nil {
					t.Fatalf("bind session before release: %v", err)
				}
			}

			err := requirePreparationError(t, operation, q.collaborators, s)
			requirePreparationRefusal(t, err, coreproto.ErrorKindSessionOwnership)
			if len(q.ends) != 0 || q.begins("task") != 1 {
				t.Fatalf("bound reservation changed session effects: begins=%d ends=%v", q.begins("task"), q.ends)
			}
			if operation == "redispatch" {
				requireEffects(t, q.collaborators, "get", "pending", "workflow", "pulse", "begin", "hydrate")
			} else {
				requireEffects(t, q.collaborators, "get", "workflow", "begin", "hydrate", "upload")
			}
			grant, err := q.provider.Reserve(t.Context(), request)
			if err != nil || grant.State != "bound" || grant.RunID == nil || *grant.RunID != opened.Binding.RunID || grant.SessionID != opened.Binding.SessionID {
				t.Fatalf("peer binding did not survive: state=%q error=%v", grant.State, err)
			}
		})
	}
}

func requirePreparationError(t *testing.T, operation string, c *collaborators, s *dispatch.Service) error {
	t.Helper()
	if operation == "redispatch" {
		c.fail = "hydrate"
	} else {
		c.fail = "upload"
	}
	err := failedPreparation(t, t.Context(), s, operation)
	if operation == "redispatch" {
		if !strings.Contains(err.Error(), "injected hydrate") {
			t.Fatalf("expected hydration failure, got %v", err)
		}
	} else if !strings.Contains(err.Error(), "workspace upload failed") || strings.Contains(err.Error(), "injected upload") {
		t.Fatalf("expected a workspace upload failure with provider diagnostics omitted, got %v", err)
	}
	return err
}

func failedPreparation(t *testing.T, ctx context.Context, s *dispatch.Service, operation string) error {
	t.Helper()
	if operation == "redispatch" {
		p, err := s.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{})
		if p != nil || err == nil {
			t.Fatalf("redispatch prepared=%t, error=%v, want a failed preparation", p != nil, err)
		}
		return err
	}
	p, err := s.PrepareEnqueue(ctx, dispatch.EnqueueInput{TaskID: "task", Target: "cloud", Executor: "engine"}, dispatch.ConfigSnapshot{})
	if p != nil || err == nil {
		t.Fatalf("enqueue prepared=%t, error=%v, want a failed preparation", p != nil, err)
	}
	return err
}

func requirePreparationRefusal(t *testing.T, err error, kind string) {
	t.Helper()
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire.ErrorKind() != kind {
		t.Fatalf("preparation error = %v, want %s", err, kind)
	}
}

type preparationProbe struct {
	*collaborators
	coreproto.DispatchLifecycleBackend
	provider      *receiptprovider.Provider
	beforeReserve func(context.Context, coreproto.WorkSessionReserveParams)
	beforeRelease func(context.Context, coreproto.WorkSessionReleaseParams)
}

func newPreparationProbeService(t *testing.T) (*dispatch.Service, *preparationProbe) {
	t.Helper()
	var q *preparationProbe
	s, _ := newServiceWithJournalEnqueuer(t, filepath.Join(t.TempDir(), "daemon.db"), func(c *collaborators) dispatch.TaskEnqueuer {
		p := c.receiptProvider()
		q = &preparationProbe{collaborators: c, DispatchLifecycleBackend: p, provider: p}
		return q
	})
	return s, q
}

func (q *preparationProbe) LifecycleBackend(context.Context) (coreproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q), nil
}

func (q *preparationProbe) Reserve(ctx context.Context, p coreproto.WorkSessionReserveParams) (coreproto.WorkSessionReserveResult, error) {
	if q.beforeReserve != nil {
		q.beforeReserve(ctx, p)
	}
	return q.provider.Reserve(ctx, p)
}

func (q *preparationProbe) Release(ctx context.Context, p coreproto.WorkSessionReleaseParams) (coreproto.WorkSessionReleaseResult, error) {
	if q.beforeRelease != nil {
		q.beforeRelease(ctx, p)
	}
	return q.provider.Release(ctx, p)
}

func TestPreparedSessionOwnership(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		for _, mode := range []string{"abandon", "accepted", "submit-failure", "reopen-failure"} {
			if !redispatch && mode == "reopen-failure" {
				continue
			}
			t.Run(fmt.Sprintf("redispatch=%v/%s", redispatch, mode), func(t *testing.T) {
				s, c := newService(t)
				submit, finalize, err := prepare(t, s, redispatch)
				if err != nil {
					t.Fatal(err)
				}
				c.effects = nil
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if mode == "abandon" {
					finalize(ctx)
					finalize(ctx)
					if err := submit(ctx); err == nil {
						t.Fatal("finalized attempt admitted")
					}
					requireEffects(t, c, "end")
					if len(c.ends) != 1 {
						t.Fatalf("end count=%d", len(c.ends))
					}
					return
				}
				if mode == "submit-failure" {
					c.fail = "submit"
				}
				if mode == "reopen-failure" {
					c.fail = "reopen"
				}
				// Observers run after acceptance: their cleanup cannot end the session.
				c.onSubscribe = func() { finalize(ctx) }
				c.onResolve = func() { finalize(ctx) }
				err = submit(context.Background())
				if (err != nil) != (mode != "accepted") {
					t.Fatalf("submit error=%v", err)
				}
				before := append([]string(nil), c.effects...)
				if err := submit(ctx); err == nil {
					t.Fatal("duplicate submission admitted")
				}
				if !reflect.DeepEqual(before, c.effects) {
					t.Fatalf("duplicate submit had effects: %v -> %v", before, c.effects)
				}
				finalize(ctx)
				finalize(ctx)
				if mode == "accepted" {
					if len(c.ends) != 0 {
						t.Fatalf("transferred session ended: %v", c.ends)
					}
					if redispatch {
						// Exclusive preliminary ownership (AC8): provider ownership replaces the old host Get proof.
						requireEffects(t, c, "reopen", "submit", "resolve", "subscribe")
					} else {
						requireEffects(t, c, "submit", "subscribe")
					}
				} else {
					// abandon returned above, accepted took the branch above, and
					// reopen-failure is skipped for enqueue, so the only modes left
					// here are submit-failure and reopen-failure.
					if len(c.ends) != 0 {
						t.Fatalf("unknown session ended: %v", c.ends)
					}
					if mode == "reopen-failure" {
						// Exclusive preliminary ownership (AC8): the guarded provider owns reopen admission.
						requireEffects(t, c, "reopen")
					} else if redispatch {
						// Exclusive preliminary ownership (AC8): no unfenced host Get authorizes this effect.
						requireEffects(t, c, "reopen", "submit")
					} else {
						requireEffects(t, c, "submit")
					}
					return
				}
			})
		}
	}
}
func TestConsumerLivenessSingleInstant(t *testing.T) {
	c := &collaborators{now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	for _, age := range []time.Duration{time.Second, time.Second + time.Nanosecond, 2 * time.Second} {
		t.Run(age.String(), func(t *testing.T) {
			calls := 0
			e, err := consumerliveness.Evaluate(context.Background(), t.TempDir(), c, consumerliveness.Policy{StaleAfter: time.Second, Now: func() time.Time { calls++; return c.now.Add(age + time.Duration(calls-1)*time.Hour) }})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("clock reads=%d", calls)
			}
			if e.DispatchAdmitted != (age <= time.Second) || *e.AgeSeconds != age.Seconds() {
				t.Fatalf("report=%+v", e)
			}
		})
	}
}

// Twenty-four concurrent admissions stay isolated. Each request carries its own
// admission key, and a contended attempt is retried under that key, as the
// admission journal contract requires (docs/architecture/dispatch-submission-journal.md):
// the journal promises a bounded busy wait and a typed refusal, not one-shot
// success under contention. Isolation is asserted through each request's own
// frozen fields and its outcome's session, not a fixed session name.
func TestDispatchRequestIsolation(t *testing.T) {
	journal, s, q := newIsolationService(t)
	c := q.collaborators
	const count = 24
	var wg sync.WaitGroup
	var mu sync.Mutex
	sessions := map[string]string{}
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			task := fmt.Sprintf("task-%d", i)
			key := "isolation-" + task
			session, ok := admitUnderSameKey(t, q, journal, task, func() (func(context.Context) (string, string, error), func(context.Context), error) {
				options := map[string]string{"opaque": task}
				p, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: task, Executor: "engine", Root: task, TargetRoot: task, Force: true, ProviderOptions: options, AdmissionKey: key}, dispatch.ConfigSnapshot{AllowCrossDirectory: true, ExecutionTimeout: time.Duration(i+1) * time.Second})
				if err != nil {
					return nil, nil, err
				}
				options["opaque"] = "changed after preparation"
				return func(ctx context.Context) (string, string, error) {
					outcome, err := p.Submit(ctx)
					if err == nil && (outcome.TaskID != task || outcome.AdmissionKey != key) {
						t.Errorf("mixed result=%+v", outcome)
					}
					return outcome.Status, outcome.SessionID, err
				}, p.FinalizeSession, nil
			})
			if ok {
				mu.Lock()
				sessions[task] = session
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	requireIsolatedAdmissions(t, c, count, sessions)
	for _, r := range c.requests {
		if r.Labels["project_root"] != r.TaskID || r.Contract.ProviderOptions["opaque"] != r.TaskID {
			t.Fatalf("mixed request=%+v", r)
		}
		var quest executor.Quest
		if err := json.Unmarshal(r.TaskSpec, &quest); err != nil {
			t.Fatal(err)
		}
		if quest.Task.ID != r.TaskID || quest.Context.Extra["root"] != r.TaskID || quest.Context.Extra[dispatch.WorkSessionExtraKey] != sessions[r.TaskID] {
			t.Fatalf("mixed quest=%+v", quest)
		}
	}
}

// requireIsolatedAdmissions checks that every request was admitted exactly
// once, in its own session. Ends may be non-empty: a Prepare-phase refusal
// ends the session it began (admitUnderSameKey asserts that), but no admitted
// session may be ended.
func requireIsolatedAdmissions(t *testing.T, c *collaborators, count int, sessions map[string]string) {
	t.Helper()
	if len(c.requests) != count || len(sessions) != count {
		t.Fatalf("requests=%d admitted=%d ends=%v", len(c.requests), len(sessions), c.ends)
	}
	seen := map[string]bool{}
	for _, r := range c.requests {
		if seen[r.TaskID] {
			t.Fatalf("duplicate task %s", r.TaskID)
		}
		seen[r.TaskID] = true
	}
	for task, session := range sessions {
		if c.ended(session) {
			t.Fatalf("admitted session %s of %s was ended", session, task)
		}
	}
}

func TestPreparedSubmissionPanicCleanup(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		t.Run(fmt.Sprint(redispatch), func(t *testing.T) {
			service, c := newService(t)
			submit, finalize, err := prepare(t, service, redispatch)
			if err != nil {
				t.Fatal(err)
			}
			c.fail = "panic-submit"
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				defer finalize(context.Background())
				_ = submit(context.Background())
			}()
			if recovered != "injected submission panic" {
				t.Fatalf("panic=%v", recovered)
			}
			if len(c.ends) != 0 {
				t.Fatalf("cleanup=%v", c.ends)
			}
			before := append([]string(nil), c.effects...)
			if err := submit(context.Background()); err == nil {
				t.Fatal("duplicate submit admitted after panic")
			}
			finalize(context.Background())
			if !reflect.DeepEqual(before, c.effects) {
				t.Fatalf("duplicate effects=%v", c.effects)
			}
		})
	}
}

// The redispatch counterpart of TestDispatchRequestIsolation, under the same
// same-key retry contract.
func TestRedispatchRequestIsolation(t *testing.T) {
	journal, service, q := newIsolationService(t)
	c := q.collaborators
	const count = 24
	var wg sync.WaitGroup
	var mu sync.Mutex
	sessions := map[string]string{}
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			task := fmt.Sprintf("task-%d", i)
			key := "isolation-" + task
			session, ok := admitUnderSameKey(t, q, journal, task, func() (func(context.Context) (string, string, error), func(context.Context), error) {
				p, err := service.PrepareRedispatch(context.Background(), dispatch.RedispatchInput{TaskID: task, Model: task, AdmissionKey: key}, dispatch.ConfigSnapshot{ExecutionTimeout: time.Duration(i+1) * time.Second})
				if err != nil {
					return nil, nil, err
				}
				return func(ctx context.Context) (string, string, error) {
					result, err := p.Submit(ctx)
					if err == nil && (result.TaskID != task || result.EscalationID != fmt.Sprintf("pause-%d", i)) {
						t.Errorf("mixed result=%+v", result)
					}
					return result.Status, result.SessionID, err
				}, p.FinalizeSession, nil
			})
			if ok {
				mu.Lock()
				sessions[task] = session
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	requireIsolatedAdmissions(t, c, count, sessions)
	for _, r := range c.requests {
		if r.Contract.Model != r.TaskID {
			t.Fatalf("mixed contract=%+v", r)
		}
		var quest executor.Quest
		if err := json.Unmarshal(r.TaskSpec, &quest); err != nil {
			t.Fatal(err)
		}
		if quest.Task.ID != r.TaskID || quest.Context.Extra[dispatch.WorkSessionExtraKey] != sessions[r.TaskID] {
			t.Fatalf("mixed quest=%+v", quest)
		}
	}
}

type oldRedispatchQueue struct{ *collaborators }

func (*oldRedispatchQueue) ValidateRunContract(context.Context) error {
	return errors.New("run_contract unsupported")
}
func TestRunContractRedispatchRefusalPrecedesSessionAndReopen(t *testing.T) {
	c := &collaborators{now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	resolver, err := process.NewProcessResolver(t.Context(), t.TempDir(), process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML}))
	if err != nil {
		t.Fatal(err)
	}
	minted := 0
	svc := dispatch.NewService(dispatch.Deps{ProjectRoot: t.TempDir(), Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c}, ProcessResolver: resolver, EscalationProvider: c, ConsumerLiveness: c, Enqueuer: &oldRedispatchQueue{c}, WorkSessionBeginner: c, MintRunID: func() string { minted++; return "run" }, Liveness: consumerliveness.Policy{Now: func() time.Time { return c.now }}})
	_, err = svc.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{})
	if err == nil || !strings.Contains(err.Error(), "run_contract") {
		t.Fatalf("old contract refusal missing: %v", err)
	}
	for _, effect := range c.effects {
		if effect == "begin" || effect == "reopen" || effect == "submit" {
			t.Fatalf("old contract caused %s", effect)
		}
	}
	if minted != 0 {
		t.Fatalf("old contract minted %d identities", minted)
	}
}
