package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/service"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"

	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// Compile-time proof that the plugin-owned SDLC provider satisfies the
// host's neutral daemon.Queue contract. This is the canonical shape
// assertion: the former host-side probe package
// (internal/testutil/fixture/daemonqueue_sdlcshape) duplicated it and was
// deleted in R3 G4 when host _test.go imports of plugins/weft-local became a
// lint-core-purity enforce-mode violation.
var _ daemon.Queue = (*SDLCQueueProvider)(nil)

const defaultLeaseReapInterval = 30 * time.Second

// queueFrontierStore is the narrow read surface the SDLC queue frontier needs
// from the plugin store: list open releases, their tasks, and each task's
// dependencies. It replaces a dependency on the former storage.FullStore
// mega-interface — the concrete plugin store (storage.Store) satisfies it.
type queueFrontierStore interface {
	ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error)
	ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error)
	ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error)
}

var _ queueFrontierStore = (storage.Store)(nil)

type SDLCQueueProvider struct {
	store          queueFrontierStore
	taskSvc        *service.TaskService
	agentID        string
	leaseTTL       time.Duration
	clock          func() time.Time
	marshalPayload func(v any) ([]byte, error)
	cacheTTL       time.Duration
	mu             sync.Mutex
	leases         map[string]*leaseState
	attempts       map[string]int
	cache          queueProviderCache
	reaperCancel   context.CancelFunc
	reaperWG       sync.WaitGroup
}

type Claimer interface {
	Claim(ctx context.Context, taskID, agentID string) error
	Release(ctx context.Context, taskID string) error
	MarkFailed(ctx context.Context, taskID, reason string) error
}

type leaseState struct {
	acquisition daemonproto.SchedulerAcquisition
	taskID      string
	releaseID   string // SDLC-specific: the scope/release ID for this lease
	expiresAt   time.Time
	attempt     int
}

type queueProviderCache struct {
	frontierKey string
	candidates  []scheduler.WorkCandidate
	deps        []scheduler.WorkDep
	cachedAt    time.Time
	valid       bool
}

// WithSchedulerLeaseClock supplies the provider clock at construction.
// The clock must be safe for concurrent calls and use the host's time domain.
func WithSchedulerLeaseClock(now func() time.Time) func(*SDLCQueueProvider) {
	return func(p *SDLCQueueProvider) {
		if now != nil {
			p.clock = now
		}
	}
}

// WithSchedulerTaskService preserves the composition root's task policy inside
// the admitted transaction; it does not create a second mutation owner.
func WithSchedulerTaskService(svc *service.TaskService) func(*SDLCQueueProvider) {
	return func(p *SDLCQueueProvider) { p.taskSvc = svc }
}
func (p *SDLCQueueProvider) taskService(full storage.Store) *service.TaskService {
	if p.taskSvc != nil {
		return p.taskSvc
	}
	return service.NewTaskService(service.DepsFromFullStore(full))
}

// NewSDLCQueueProvider retains its legacy Claimer argument for source compatibility.
// Grants and effects use the task service inside the admitted storage writer;
// WithSchedulerTaskService supplies the composition root's configured policy.
func NewSDLCQueueProvider(ctx context.Context, store queueFrontierStore, _ Claimer, agentID string, leaseTTL time.Duration, reapInterval time.Duration, options ...func(*SDLCQueueProvider)) *SDLCQueueProvider {
	if ctx == nil {
		ctx = context.Background()
	}
	if reapInterval <= 0 {
		reapInterval = defaultLeaseReapInterval
	}

	p := &SDLCQueueProvider{
		store:          store,
		agentID:        agentID,
		leaseTTL:       leaseTTL,
		clock:          time.Now,
		marshalPayload: json.Marshal,
		cacheTTL:       time.Second,
		leases:         make(map[string]*leaseState),
		attempts:       make(map[string]int),
	}

	for _, option := range options {
		option(p)
	}

	reaperCtx, cancel := context.WithCancel(ctx)
	p.reaperCancel = cancel
	p.reaperWG.Add(1)
	go func() {
		defer p.reaperWG.Done()

		ticker := time.NewTicker(reapInterval)
		defer ticker.Stop()

		for {
			select {
			case <-reaperCtx.Done():
				return
			case <-ticker.C:
				p.reapExpiredLeases(reaperCtx)
			}
		}
	}()

	return p
}

// Stop cancels the background reaper and waits for it to exit. It is safe to
// call more than once, including after the parent context has been cancelled.
func (p *SDLCQueueProvider) Stop() {
	p.reaperCancel()
	p.reaperWG.Wait()
}

func (p *SDLCQueueProvider) Lease(ctx context.Context, window daemon.FrontierWindow) (daemon.WorkLease, error) {
	if err := ctx.Err(); err != nil {
		return daemon.WorkLease{}, err
	}

	candidates, deps, scopeIDs, err := p.listWork(ctx, window)
	if err != nil {
		return daemon.WorkLease{}, classifyStoreError(err)
	}

	eligible := scheduler.SelectWork(scopeIDs, candidates, deps)
	if len(eligible) == 0 {
		return daemon.WorkLease{}, daemon.ErrNoWork
	}

	var lastConflict error
	for _, taskID := range eligible {
		candidate, ok := findCandidate(candidates, taskID)
		if !ok {
			return daemon.WorkLease{}, fmt.Errorf("%w: selected task %q was not listed", ErrProviderInternal, taskID)
		}

		payload, err := p.buildLeasePayload(taskID, candidate)
		if err != nil {
			return daemon.WorkLease{}, err
		}

		port, ok := p.store.(storage.SchedulerLifecycleStore)
		full, fullOK := p.store.(storage.Store)
		root, rootOK := p.store.(interface{ WorkflowProjectRoot() string })
		if !ok || !fullOK || !rootOK {
			return daemon.WorkLease{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
		}
		svc := p.taskService(full)
		acquisition, expiry, grantErr := port.GrantSchedulerAcquisition(ctx, taskID, root.WorkflowProjectRoot(), p.agentID, p.leaseTTL, p.clock, func(tx storage.Store) error {
			_, e := svc.InTransaction(tx).Claim(ctx, taskID, p.agentID)
			return e
		})
		if grantErr != nil {
			classified := classifyStoreError(grantErr)
			if errors.Is(classified, daemon.ErrLeaseConflict) {
				lastConflict = classified
				continue
			}
			return daemon.WorkLease{}, classified
		}

		return p.registerLease(taskID, candidate, payload, acquisition, expiry), nil
	}

	if lastConflict != nil {
		return daemon.WorkLease{}, lastConflict
	}
	return daemon.WorkLease{}, daemon.ErrNoWork
}

func (p *SDLCQueueProvider) buildLeasePayload(taskID string, candidate scheduler.WorkCandidate) ([]byte, error) {
	// The payload encodes SDLC-specific fields for the hydrator.
	// PriorityRank is numeric (scheduler-internal); the hydrator reads
	// priority as a string label from the task store, not from here.
	payload, err := p.marshalPayload(map[string]any{
		"id":         taskID,
		"release_id": candidate.ScopeID,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProviderInternal, err)
	}
	return payload, nil
}

func (p *SDLCQueueProvider) registerLease(taskID string, candidate scheduler.WorkCandidate, payload []byte, acquisition daemonproto.SchedulerAcquisition, expiresAt time.Time) daemon.WorkLease {
	p.mu.Lock()
	p.attempts[taskID]++
	attempt := p.attempts[taskID]
	token := acquisition.Lease.Token
	p.leases[token] = &leaseState{
		acquisition: acquisition,
		taskID:      taskID,
		releaseID:   candidate.ScopeID, // SDLC: ScopeID == ReleaseID for this plugin
		expiresAt:   expiresAt,
		attempt:     attempt,
	}
	p.mu.Unlock()

	return hostproto.BindLease(acquisition, daemon.WorkLease{
		LeaseToken: token,
		Item: daemon.WorkItem{
			Key:      taskID,
			Kind:     "weftlocal.sdlc-task",
			Priority: candidate.PriorityRank,
			Payload:  payload,
			Metadata: map[string]string{"release_id": candidate.ScopeID, "task_id": taskID},
		},
		ExpiresAt: expiresAt,
		Attempt:   attempt,
	})
}

func (p *SDLCQueueProvider) Ack(ctx context.Context, token string) error {
	a, err := p.capturedAcquisition(ctx, token)
	if err != nil {
		return err
	}
	_, err = p.UpdateAcquisition(ctx, a, daemonproto.MethodSchedulerAck, 0)
	return err
}

func (p *SDLCQueueProvider) Fail(ctx context.Context, token, reason string) error {
	a, err := p.capturedAcquisition(ctx, token)
	if err != nil {
		return err
	}
	return p.failAcquisition(ctx, a, reason)
}

// Nack returns a leased task to the queue without terminally failing it. Unlike
// Fail, it releases the task claim instead of MarkFailed and preserves attempt
// accounting so the next lease token continues incrementing.
func (p *SDLCQueueProvider) Nack(ctx context.Context, token, reason string) error {
	a, err := p.capturedAcquisition(ctx, token)
	if err != nil {
		return err
	}
	_, err = p.UpdateAcquisition(ctx, a, daemonproto.MethodSchedulerNack, 0)
	return err
}

// ReapSummary distinguishes resolved retirement from retry and uncertainty.
type ReapSummary struct{ Retired, Released, Deferred int }

func (p *SDLCQueueProvider) reapExpiredLeases(ctx context.Context) {
	opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := p.ReapExpiredLeases(opCtx); err != nil {
		slog.Warn("scheduler lease reconciliation deferred", "error", err)
	}
}

// ReapExpiredLeases reconciles actual scheduler acquisitions, not pool rows.
// Missing evidence and version conflicts retain the entry for a later pass.
func (p *SDLCQueueProvider) ReapExpiredLeases(ctx context.Context) (ReapSummary, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var summary ReapSummary
	port, ok := p.store.(storage.SchedulerLifecycleStore)
	if !ok {
		return summary, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
	}
	candidates, err := port.SchedulerRecoveryCandidates(ctx, p.clock())
	if err != nil {
		return summary, err
	}
	// Volatile entries are discovery hints only. The common persisted owner
	// still decides admission, including hints for settled/replaced heads.
	seen := make(map[string]bool, len(candidates))
	for _, a := range candidates {
		seen[a.AcquisitionID] = true
	}
	p.mu.Lock()
	for _, state := range p.leases {
		if !state.expiresAt.After(p.clock()) && !seen[state.acquisition.AcquisitionID] {
			candidates = append(candidates, state.acquisition)
		}
	}
	p.mu.Unlock()
	var failures []error
	for _, a := range candidates {
		if err := ctx.Err(); err != nil {
			return summary, errors.Join(append(failures, err)...)
		}
		retry := false
		_, err := p.updateAcquisition(ctx, a, "recover", 0, &retry)
		if err != nil {
			var refused *transport.ProtocolError
			if errors.As(err, &refused) && refused.ErrorKind() == daemonproto.ErrorKindLifecycleFenced {
				p.mu.Lock()
				if state := p.leases[a.Lease.Token]; state != nil && state.acquisition == a {
					delete(p.leases, a.Lease.Token)
					p.invalidateCacheLocked()
				}
				p.mu.Unlock()
				summary.Retired++
				continue
			}
			summary.Deferred++
			failures = append(failures, err)
			continue
		}
		if retry {
			summary.Released++
		} else {
			summary.Retired++
			p.mu.Lock()
			p.discardRoutingCaptureLocked(a, true)
			p.mu.Unlock()
		}
	}

	return summary, errors.Join(failures...)
}

// SchedulerTaskDecision is the recorded-state rule shared by lease expiry and
// host timeout recovery. Retry does not itself authorize a task mutation.
type SchedulerTaskDecision struct{ Retry, Release bool }

// SchedulerClaimWorkStatuses is the single owned-work status definition.
func SchedulerClaimWorkStatuses() []model.TaskStatus {
	return []model.TaskStatus{model.TaskStatusClaimed, model.TaskStatusInProgress}
}

// ClassifySchedulerTask never reopens a recorded outcome or borrows a foreign
// claim. Callers must separately fence their own acquisition/execution holds.
func ClassifySchedulerTask(task *model.Task, agentID string) (SchedulerTaskDecision, error) {
	if task == nil || !model.IsTaskStatus(string(task.Status)) {
		return SchedulerTaskDecision{}, errors.New("scheduler reconciliation does not recognize task state")
	}
	for _, status := range SchedulerClaimWorkStatuses() {
		if task.Status == status {
			if task.ClaimedBy != agentID {
				return SchedulerTaskDecision{}, errors.New("scheduler acquisition has a different owner")
			}
			return SchedulerTaskDecision{Retry: true, Release: true}, nil
		}
	}
	switch task.Status {
	case model.TaskStatusTodo, model.TaskStatusReadyForImplementation, model.TaskStatusNeedsDesign, model.TaskStatusDesignReady:
		if task.ClaimedBy != "" {
			return SchedulerTaskDecision{}, errors.New("work state retains an unresolved claimant")
		}
		return SchedulerTaskDecision{Retry: true}, nil
	default:
		// Recorded outcomes and paused work are never reopened.
		return SchedulerTaskDecision{}, nil
	}
}

func (p *SDLCQueueProvider) Extend(ctx context.Context, token string, by time.Duration) (time.Time, error) {
	a, err := p.capturedAcquisition(ctx, token)
	if err != nil {
		return time.Time{}, err
	}
	return p.UpdateAcquisition(ctx, a, daemonproto.MethodSchedulerExtend, by)
}

func (p *SDLCQueueProvider) listWork(ctx context.Context, window daemon.FrontierWindow) ([]scheduler.WorkCandidate, []scheduler.WorkDep, []string, error) {
	key := frontierCacheKey(window.IDs)
	now := p.clock()

	p.mu.Lock()
	if p.cache.valid && p.cache.frontierKey == key && p.cache.cachedAt.Add(p.cacheTTL).After(now) {
		candidates := cloneCandidates(p.cache.candidates)
		deps := cloneWorkDeps(p.cache.deps)
		p.mu.Unlock()
		return candidates, deps, scopeIDsForWindow(window.IDs, candidates), nil
	}
	p.mu.Unlock()

	var (
		candidates []scheduler.WorkCandidate
		deps       []scheduler.WorkDep
		err        error
	)
	if len(window.IDs) == 0 {
		candidates, deps, err = ListAllOpenWork(ctx, p.store)
	} else {
		candidates, deps, err = ListWorkForScopes(ctx, p.store, window.IDs)
	}
	if err != nil {
		return nil, nil, nil, err
	}

	p.mu.Lock()
	p.cache = queueProviderCache{
		frontierKey: key,
		candidates:  cloneCandidates(candidates),
		deps:        cloneWorkDeps(deps),
		cachedAt:    p.clock(),
		valid:       true,
	}
	p.mu.Unlock()

	return candidates, deps, scopeIDsForWindow(window.IDs, candidates), nil
}

func (p *SDLCQueueProvider) invalidateCacheLocked() {
	p.cache = queueProviderCache{}
}

func frontierCacheKey(ids []string) string {
	scopeIDs := append([]string(nil), ids...)
	sort.Strings(scopeIDs)
	return strings.Join(scopeIDs, "|")
}

func scopeIDsForWindow(ids []string, candidates []scheduler.WorkCandidate) []string {
	if len(ids) > 0 {
		return append([]string(nil), ids...)
	}

	seen := make(map[string]struct{})
	scopeIDs := make([]string, 0)
	for _, c := range candidates {
		if c.ScopeID == "" {
			continue
		}
		if _, ok := seen[c.ScopeID]; ok {
			continue
		}
		seen[c.ScopeID] = struct{}{}
		scopeIDs = append(scopeIDs, c.ScopeID)
	}
	return scopeIDs
}

func cloneCandidates(in []scheduler.WorkCandidate) []scheduler.WorkCandidate {
	return append([]scheduler.WorkCandidate(nil), in...)
}

func cloneWorkDeps(in []scheduler.WorkDep) []scheduler.WorkDep {
	return append([]scheduler.WorkDep(nil), in...)
}

func findCandidate(candidates []scheduler.WorkCandidate, taskID string) (scheduler.WorkCandidate, bool) {
	for _, c := range candidates {
		if c.ID == taskID {
			return c, true
		}
	}
	return scheduler.WorkCandidate{}, false
}
