//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// deadlineProbe stands at the provider boundary, including a cooperative
// transport which can block until cancellation without leaving a late writer.
type deadlineProbe struct {
	*collaborators
	t               *testing.T
	lifecycle       dispatch.DispatchLifecycle
	start           dispatch.WorkflowStartStateResolver
	mu              sync.Mutex
	deadline        time.Time
	seen            map[string]int
	block           string
	unknown         bool
	cleanupExpected bool
	cleanupSeen     int
	// blocked, when set, is closed once the call named by block starts waiting.
	blocked       chan struct{}
	blockedOnce   sync.Once
	expireOnBlock func()
	// budget is the context of the first call, which runs under the
	// preparation budget, so a test can wait for that budget's expiry.
	budget context.Context
}

func (p *deadlineProbe) call(ctx context.Context, name string) error {
	d, ok := ctx.Deadline()
	if !ok {
		return fmt.Errorf("%s: missing preparation deadline", name)
	}
	p.mu.Lock()
	if p.deadline.IsZero() {
		p.deadline, p.budget = d, ctx
	}
	// Exact reconciliation state machine: only witnessed cancellation permits a separately bounded detached deadline.
	if !d.Equal(p.deadline) && p.cleanupExpected && name == "dedup" && ctx.Err() == nil && time.Until(d) > 0 && time.Until(d) <= 5*time.Second {
		// Exact reconciliation state machine: compensation has a separately bounded detached grace after cancellation.
		p.cleanupSeen++
	} else if !d.Equal(p.deadline) {
		p.t.Errorf("%s: deadline reset from %s to %s", name, p.deadline, d)
	}
	p.seen[name]++
	p.mu.Unlock()
	if name == p.block {
		if p.blocked != nil {
			p.blockedOnce.Do(func() { close(p.blocked) })
		}
		if p.expireOnBlock != nil {
			p.expireOnBlock()
		}
		watchdog := time.NewTimer(5 * time.Second)
		defer watchdog.Stop()
		select {
		case <-ctx.Done():
			p.mu.Lock()
			p.cleanupExpected = true
			p.mu.Unlock()
		case <-watchdog.C:
			return errors.New("transport watchdog: preparation failed to cancel")
		}
	}
	return ctx.Err()
}
func (p *deadlineProbe) ValidateRunContract(ctx context.Context) error {
	return p.call(ctx, "contract")
}
func (p *deadlineProbe) SubmissionDedupContract(ctx context.Context) (dispatch.SubmissionDedupAttestation, error) {
	if err := p.call(ctx, "dedup"); err != nil {
		return dispatch.SubmissionDedupAttestation{}, err
	}
	return p.collaborators.SubmissionDedupContract(ctx)
}
func (p *deadlineProbe) Get(ctx context.Context, id string) (*dispatch.DispatchTask, error) {
	if err := p.call(ctx, "get"); err != nil {
		return nil, err
	}
	return p.lifecycle.Get(ctx, id)
}
func (p *deadlineProbe) ProjectProcessNameForTask(ctx context.Context, id string) (string, error) {
	if err := p.call(ctx, "workflow"); err != nil {
		return "", err
	}
	return p.lifecycle.ProjectProcessNameForTask(ctx, id)
}
func (p *deadlineProbe) Hydrate(ctx context.Context, args map[string]any) (*executor.Quest, error) {
	if err := p.call(ctx, "hydrate"); err != nil {
		return nil, err
	}
	quest, err := p.collaborators.Hydrate(ctx, args)
	if quest != nil {
		quest.Task.Title = "Preparation deadline verification"
	}
	return quest, err
}
func (p *deadlineProbe) ResolveWorkflowStartState(ctx context.Context, req dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	if err := p.call(ctx, "start-state"); err != nil {
		return dispatch.WorkflowStartStateAnswer{}, err
	}
	return p.start.ResolveWorkflowStartState(ctx, req)
}
func (p *deadlineProbe) CreateTask(ctx context.Context, _, _, _, _ string) (string, error) {
	return "created-task", p.call(ctx, "create")
}
func (p *deadlineProbe) BeginWorkSession(ctx context.Context, args dispatch.WorkSessionBegin) (*dispatch.WorkSessionRecord, error) {
	if err := p.call(ctx, "begin"); err != nil {
		return nil, err
	}
	return p.collaborators.BeginWorkSession(ctx, args)
}
func (p *deadlineProbe) Upload(ctx context.Context, id, root string) (*daemonproto.WorkspaceUploadResult, error) {
	if err := p.call(ctx, "upload"); err != nil {
		return nil, err
	}
	return p.collaborators.Upload(ctx, id, root)
}
func (p *deadlineProbe) SubmitTask(ctx context.Context, req dispatch.EnqueueRequest) error {
	if err := p.call(ctx, "submit"); err != nil {
		if p.unknown {
			return err // No evidence of nonacceptance: keep the session held.
		}
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: err}
	}
	return p.collaborators.SubmitTask(ctx, req)
}
func (p *deadlineProbe) ReopenForRedispatch(ctx context.Context, id, reason, actor string) error {
	if err := p.call(ctx, "reopen"); err != nil {
		return err
	}
	return p.collaborators.ReopenForRedispatch(ctx, id, reason, actor)
}
func (p *deadlineProbe) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
	if err := p.call(ctx, "pending"); err != nil {
		return nil, err
	}
	return p.collaborators.ListPendingEscalations(ctx)
}
func (p *deadlineProbe) ResolveEscalation(ctx context.Context, id, answer, model string) (*escalation.Escalation, error) {
	if err := p.call(ctx, "resolve"); err != nil {
		return nil, err
	}
	return p.collaborators.ResolveEscalation(ctx, id, answer, model)
}
func (p *deadlineProbe) LastConsumerPulse(ctx context.Context, root string) (hostproto.WorkerLivenessResult, error) {
	if err := p.call(ctx, "pulse"); err != nil {
		return hostproto.WorkerLivenessResult{}, err
	}
	return p.collaborators.LastConsumerPulse(ctx, root)
}

type deadlineAttempt struct {
	submit   func(context.Context) error
	finalize func(context.Context)
}

func deadlineFixture(t *testing.T, entry string) (dispatch.Deps, *deadlineProbe, func(context.Context, *dispatch.Service) (deadlineAttempt, error)) {
	t.Helper()
	deps, c := newRedispatchFixture(t)
	p := &deadlineProbe{collaborators: c.collaborators, lifecycle: c, t: t, seen: map[string]int{}}
	if entry == "dispatch/adhoc" {
		var policy *adhoctest.RangeTaskPolicy
		deps, _, policy = adhoctest.Ranged(t, adhoctest.BaselineWorkflow, &adhoctest.BaselineGates{})
		p.lifecycle = policy
		p.start = policy
		deps.WorkflowStartStateResolver = p
		original := deps.Adhoc.TaskCall
		deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			if method == daemonproto.MethodTaskAdhocContract || method == daemonproto.MethodTaskAdhocReserve || method == daemonproto.MethodTaskRangePosition {
				if err := p.call(ctx, method); err != nil {
					return nil, err
				}
			}
			return original(ctx, method, raw)
		}
	}
	deps.Hydration = &dispatch.DispatchDeps{Lifecycle: p, Hydrator: p, KnowledgeSearch: func(ctx context.Context, _, _ string, _ int) (*knowledge.SearchResult, error) {
		return nil, p.call(ctx, "knowledge")
	}}
	deps.Enqueuer, deps.WorkSessionBeginner, deps.WorkspaceUploader = p, p, p
	deps.TaskCreator = p
	if e, ok := deps.EscalationProvider.(*receiptprovider.Escalations); ok {
		e.Source = p
	}
	deps.ConsumerLiveness = p
	deps.PrerequisitePolicy = func(ctx context.Context, _ dispatch.DispatchTask, _ bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: true}, p.call(ctx, "policy")
	}
	deps.ModelCatalog = func(ctx context.Context) ([]string, error) { return []string{"model"}, p.call(ctx, "models") }
	prepare := func(ctx context.Context, s *dispatch.Service) (deadlineAttempt, error) {
		input := dispatch.EnqueueInput{TaskID: "task", Executor: "engine", Model: "model", Target: "cloud"}
		cfg := dispatch.ConfigSnapshot{}
		switch entry {
		case "enqueue":
			q, err := s.PrepareEnqueue(ctx, input, cfg)
			if err != nil {
				return deadlineAttempt{}, err
			}
			return deadlineAttempt{func(ctx context.Context) error { _, err := q.Submit(ctx); return err }, q.FinalizeSession}, nil
		case "redispatch":
			q, err := s.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task", Executor: "engine", Model: "model"}, cfg)
			if err != nil {
				return deadlineAttempt{}, err
			}
			return deadlineAttempt{func(ctx context.Context) error { _, err := q.Submit(ctx); return err }, q.FinalizeSession}, nil
		default:
			placement := "pool"
			if entry == "dispatch/default" {
				placement = ""
			}
			if entry == "dispatch/adhoc" {
				placement = "adhoc"
				input = dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Model: "model"}
			}
			q, err := s.PrepareDispatch(ctx, dispatch.DispatchInput{Placement: placement, EnqueueInput: input}, cfg)
			if err != nil {
				return deadlineAttempt{}, err
			}
			return deadlineAttempt{func(ctx context.Context) error { _, err := q.Submit(ctx); return err }, q.FinalizeSession}, nil
		}
	}
	return deps, p, prepare
}

func TestPreparationDeadlineAllEntries(t *testing.T) {
	for _, entry := range []string{"enqueue", "redispatch", "dispatch/pool", "dispatch/default", "dispatch/adhoc"} {
		t.Run(entry, func(t *testing.T) {
			deps, p, prepare := deadlineFixture(t, entry)
			// The default itself must work with Background; a test-only override
			// cannot be the only reason production calls receive a deadline.
			started := time.Now()
			q, err := prepare(context.Background(), dispatch.NewService(deps))
			if err != nil {
				t.Fatal(err)
			}
			defer q.finalize(context.Background())
			if err := q.submit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if p.deadline.Before(started.Add(dispatch.DefaultPreparationTimeout)) || p.deadline.After(time.Now().Add(dispatch.DefaultPreparationTimeout)) {
				t.Fatalf("wrong default preparation deadline %v", p.deadline)
			}
			want := []string{"get", "hydrate", "models", "policy"}
			if entry == "redispatch" {
				want = []string{"get", "hydrate", "models", "pending", "pulse", "reopen", "resolve"}
			}
			if entry == "dispatch/adhoc" {
				want = append(want, "start-state", daemonproto.MethodTaskAdhocContract, daemonproto.MethodTaskAdhocReserve)
			} else {
				want = append(want, "contract", "begin", "dedup", "submit", "knowledge")
			}
			for _, name := range want {
				if p.seen[name] == 0 {
					t.Errorf("deadline witness not exercised: %s; saw %v", name, p.seen)
				}
			}
			if len(p.ends) != 0 || (entry == "dispatch/adhoc" && p.seen["begin"] != 0) {
				t.Fatalf("fast acceptance/session ownership changed: begins=%d ends=%v", p.seen["begin"], p.ends)
			}
		})
	}
}

func TestPreparationDeadlineBlockingSubmission(t *testing.T) {
	for _, entry := range []string{"enqueue", "redispatch", "dispatch/pool", "dispatch/adhoc"} {
		t.Run(entry, func(t *testing.T) {
			deps, p, prepare := deadlineFixture(t, entry)
			// Expire only inside the blocking transport. If the journal read
			// times out first, submission is unknown and the session is held.
			caller, expire, arms := preparationTimer(t)
			p.expireOnBlock = expire
			deps.PreparationTimeout = time.Second
			var engineStarts atomic.Int32
			if deps.Adhoc != nil {
				factory := deps.Adhoc.EngineFactory
				deps.Adhoc.EngineFactory = func(name string) (coreexec.RuntimeEngine, error) {
					engineStarts.Add(1)
					return factory(name)
				}
			}
			p.block = "submit"
			if entry == "dispatch/adhoc" {
				p.block = daemonproto.MethodTaskAdhocReserve
			}
			started := time.Now()
			q, err := prepare(caller, dispatch.NewService(deps))
			if err != nil {
				t.Fatal(err)
			}
			err = q.submit(context.Background())
			endsAtSubmit := len(p.ends)
			q.finalize(context.Background())
			q.finalize(context.Background())
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 5*time.Second {
				t.Fatalf("blocking transport not unwound: %v in %s", err, time.Since(started))
			}
			if arms() != 1 || p.seen[p.block] != 1 || !p.cleanupExpected {
				t.Fatalf("expected one preparation expiry at %s: arms=%d calls=%v cancelled=%t", p.block, arms(), p.seen, p.cleanupExpected)
			}
			// Submit compensates a rejection synchronously. The dedup probe
			// witnesses the separate detached deadline during finalization.
			if entry != "dispatch/adhoc" && p.cleanupSeen == 0 {
				t.Fatal("detached compensation grace was not observed")
			}
			wantEnds := 1
			if entry == "dispatch/adhoc" {
				wantEnds = 0
				if p.seen["begin"] != 0 {
					t.Fatal("ad hoc preparation opened a work session")
				}
				if engineStarts.Load() != 0 {
					t.Fatal("expired admission started an engine")
				}
				db, err := sql.Open("sqlite", filepath.Join(deps.ProjectRoot, ".weft", "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				var active int
				if err := db.QueryRow("SELECT count(*) FROM adhoc_grants WHERE state NOT IN " + adhoclease.GrantReleasedStatesSQL()).Scan(&active); err != nil || active != 0 {
					t.Fatalf("expired admission left active authority: count=%d err=%v", active, err)
				}
			}
			if endsAtSubmit != wantEnds || len(p.ends) != wantEnds {
				t.Fatalf("session ends at submit=%d after finalization=%v want %d", endsAtSubmit, p.ends, wantEnds)
			}
		})
	}
}

func (q *deadlineProbe) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProviderFor(q)), nil
}
