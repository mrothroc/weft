package executor

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/engineenv"
)

// ExecutorConfig describes a named executor backend loaded from daemon config.
type ExecutorConfig struct {
	// EnvAllowlist is an operator-owned replacement for ambient defaults.
	// A nil list selects defaults and an explicit empty list selects nothing.
	EnvAllowlist []string
	// ExecutionTimeout is the resolved invocation duration; zero inherits context.
	ExecutionTimeout time.Duration
	Options          map[string]string
	Name             string
	Adapter          string
	// Model is the AI model name passed to a CLI engine (e.g. "opus",
	// "gpt-5"). It is NOT a filesystem path; adapters that spawn a binary
	// must use BinaryPath/Args for the executable, not Model.
	Model string
	// BinaryPath is the executable to spawn for process-style adapters
	// (e.g. the stdio adapter). Empty means the adapter default.
	BinaryPath string
	// Args are extra command-line arguments passed to the spawned binary
	// for process-style adapters.
	Args          []string
	CostTier      string // "high", "medium", "low"
	MaxConcurrent int
	// Sandbox is the execution sandbox mode for adapters that support one
	// (codex: read-only, workspace-write, danger-full-access). Empty means
	// the adapter's default (codex: workspace-write).
	Sandbox string
	// WorkDir is the adapter-level default working directory for adapters
	// that support one (codex: passed as `-C <dir>`). Empty means the
	// adapter's default / per-lease workspace.
	WorkDir string
	Profile *ExecutorProfile `json:"profile,omitempty"`

	Invocation *InvocationSettings `json:"-"`
}

// ExecutorInfo provides read-only metadata about a registered executor.
type ExecutorInfo struct {
	Name           string
	Adapter        string
	Model          string
	CostTier       string
	MaxConcurrent  int
	ActiveSessions int
	Profile        *ExecutorProfile `json:"profile,omitempty"`
}

// AdapterFactory is a function that creates an Executor from config.
type AdapterFactory func(cfg ExecutorConfig) (Executor, error)

// LookPathFunc locates a binary on PATH, abstracting exec.LookPath so adapter
// factories (and the registries built from them) are testable without the
// engine binaries installed. A nil LookPathFunc means exec.LookPath.
type LookPathFunc func(name string) (string, error)

// Semaphore is a counting semaphore backed by a buffered channel.
// It supports non-blocking acquire via TryAcquire and signals capacity
// changes on a notification channel.
type Semaphore struct {
	ch     chan struct{}
	max    int
	notify chan struct{} // closed-and-replaced on each Release to wake waiters
	mu     sync.Mutex    // protects ch, max, and notify channel swap
}

// NewSemaphore creates a counting semaphore with the given capacity.
func NewSemaphore(n int) *Semaphore {
	if n < 1 {
		n = 1
	}
	ch := make(chan struct{}, n)
	for i := 0; i < n; i++ {
		ch <- struct{}{}
	}
	return &Semaphore{
		ch:     ch,
		max:    n,
		notify: make(chan struct{}),
	}
}

// TryAcquire attempts a non-blocking acquire. Returns true if a slot was acquired.
// The lock is held during the channel operation to prevent races with Resize,
// which may replace the channel.
func (s *Semaphore) TryAcquire() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.ch:
		return true
	default:
		return false
	}
}

// Release returns a slot to the semaphore and signals waiters.
// The lock is held during the channel send to prevent races with Resize,
// which may replace the channel. A non-blocking send prevents deadlock
// if Release is called more times than Acquire (defensive guard).
func (s *Semaphore) Release() {
	s.mu.Lock()
	select {
	case s.ch <- struct{}{}:
		// token returned successfully
	default:
		// channel full — caller released more than acquired; log but don't block
		slog.Warn("semaphore: Release called on full channel, ignoring")
	}
	old := s.notify
	s.notify = make(chan struct{})
	s.mu.Unlock()
	close(old)
}

// Available returns the number of available slots.
func (s *Semaphore) Available() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ch)
}

// Max returns the maximum capacity.
func (s *Semaphore) Max() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.max
}

// Active returns the number of currently acquired (in-use) slots.
func (s *Semaphore) Active() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.max - len(s.ch)
}

// Resize adjusts the semaphore capacity to newMax. It returns an error if
// newMax is negative or less than the number of currently active slots.
// Resize adds or removes tokens from the buffered channel as needed and
// replaces the channel when growing beyond the current buffer capacity.
func (s *Semaphore) Resize(newMax int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if newMax < 0 {
		return fmt.Errorf("capacity must be non-negative, got %d", newMax)
	}
	active := s.max - len(s.ch)
	if newMax < active {
		return fmt.Errorf("cannot resize to %d: %d slots currently active", newMax, active)
	}

	oldMax := s.max
	if newMax == oldMax {
		return nil
	}

	if newMax > cap(s.ch) {
		// Need a larger channel. Drain existing free tokens, create new channel,
		// fill with the correct number of free tokens.
		newCh := make(chan struct{}, newMax)
		// Drain old channel (remove free tokens).
		for {
			select {
			case <-s.ch:
			default:
				goto drained
			}
		}
	drained:
		// Add free tokens for the new capacity.
		free := newMax - active
		for i := 0; i < free; i++ {
			newCh <- struct{}{}
		}
		s.ch = newCh
	} else if newMax > oldMax {
		// Growing within existing buffer capacity — add tokens.
		diff := newMax - oldMax
		for i := 0; i < diff; i++ {
			s.ch <- struct{}{}
		}
	} else {
		// Shrinking — remove free tokens.
		// Safe: we verified newMax >= active above, so enough free tokens exist.
		diff := oldMax - newMax
		for i := 0; i < diff; i++ {
			<-s.ch
		}
	}

	s.max = newMax

	// If capacity increased, notify waiters that slots are available.
	if newMax > oldMax {
		old := s.notify
		s.notify = make(chan struct{})
		close(old)
	}

	return nil
}

// NotifyChan returns a channel that is closed when a slot becomes available.
// Callers should call this again after each notification to get a fresh channel.
func (s *Semaphore) NotifyChan() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.notify
}

// registeredExecutor pairs an Executor with its config, session tracking, and semaphore.
// activeSessions is maintained separately from semaphore.Active() as a double-release
// guard: it prevents semaphore corruption if Release is called more times than Acquire
// (defensive coding against executor bugs). It also avoids lock nesting since Semaphore
// methods hold their own lock.
type registeredExecutor struct {
	executor       Executor
	config         ExecutorConfig
	activeSessions int
	semaphore      *Semaphore
}

// ExecutorRegistry manages a set of named executors loaded from configuration.
// It is safe for concurrent use. Each executor has a per-executor counting
// semaphore initialized to MaxConcurrent for concurrency limiting.
type ExecutorRegistry struct {
	mu        sync.RWMutex
	executors map[string]*registeredExecutor
	factories map[string]AdapterFactory
	// nil preserves legacy registration; an explicit empty inventory selects none.
	inventory map[string]struct{}
}

// NewExecutorRegistry creates an empty registry with no adapters registered.
func NewExecutorRegistry() *ExecutorRegistry {
	return &ExecutorRegistry{
		executors: make(map[string]*registeredExecutor),
		factories: make(map[string]AdapterFactory),
	}
}

// RegisterAdapter registers a factory function for the given adapter name.
// This must be called before LoadFromConfig for any adapter type used in config.
func (r *ExecutorRegistry) RegisterAdapter(name string, factory AdapterFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.factories[name] = factory
}

// RegisteredNames returns all loaded named execution capabilities, including
// entries outside the automatic inventory. A nil registry returns no names.
// Useful for validating user input (e.g. detecting when a model name
// is actually an engine name).
func (r *ExecutorRegistry) RegisteredNames() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.executors))
	for name := range r.executors {
		names = append(names, name)
	}
	return names
}

// RegisteredAdapterNames returns the adapter names that have a factory
// registered on this registry. Distinct from RegisteredNames, which lists
// configured EXECUTORS (a name may map to any adapter).
func (r *ExecutorRegistry) RegisteredAdapterNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.factories))
	for name := range r.factories {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// LoadFromConfig instantiates executors from the given configuration entries.
// Each config entry's Adapter field must match a previously registered adapter factory.
// Returns an error if any adapter is unknown or factory creation fails.
func (r *ExecutorRegistry) LoadFromConfig(configs []ExecutorConfig) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, cfg := range configs {
		cfg = cloneExecutorConfig(cfg)
		if err := engineenv.ValidateAllowlist(cfg.EnvAllowlist); err != nil {
			return fmt.Errorf("executor %q: %w", cfg.Name, err)
		}
		factory, ok := r.factories[cfg.Adapter]
		if !ok {
			return fmt.Errorf("unknown adapter %q for executor %q", cfg.Adapter, cfg.Name)
		}

		exec, err := factory(cloneExecutorConfig(cfg))
		if err != nil {
			return fmt.Errorf("creating executor %q (adapter %q): %w", cfg.Name, cfg.Adapter, err)
		}

		r.executors[cfg.Name] = &registeredExecutor{
			executor:  exec,
			config:    cfg,
			semaphore: NewSemaphore(cfg.MaxConcurrent),
		}
	}

	return nil
}

// LoadFromConfigBestEffort tries each config and skips failures instead of
// aborting. Successfully created executors are registered normally. Failures
// are logged at Info level and returned as a slice for diagnostics.
func (r *ExecutorRegistry) LoadFromConfigBestEffort(configs []ExecutorConfig) []error {
	r.mu.Lock()
	defer r.mu.Unlock()

	var errs []error
	for _, cfg := range configs {
		cfg = cloneExecutorConfig(cfg)
		if err := engineenv.ValidateAllowlist(cfg.EnvAllowlist); err != nil {
			errs = append(errs, fmt.Errorf("executor %q: %w", cfg.Name, err))
			continue
		}
		factory, ok := r.factories[cfg.Adapter]
		if !ok {
			err := fmt.Errorf("unknown adapter %q for executor %q", cfg.Adapter, cfg.Name)
			slog.Info("skipping executor: adapter not registered", "executor", cfg.Name, "adapter", cfg.Adapter)
			errs = append(errs, err)
			continue
		}

		exec, err := factory(cloneExecutorConfig(cfg))
		if err != nil {
			slog.Info("skipping executor: factory creation failed", "executor", cfg.Name, "adapter", cfg.Adapter, "error", err)
			errs = append(errs, fmt.Errorf("creating executor %q (adapter %q): %w", cfg.Name, cfg.Adapter, err))
			continue
		}

		r.executors[cfg.Name] = &registeredExecutor{
			executor:  exec,
			config:    cfg,
			semaphore: NewSemaphore(cfg.MaxConcurrent),
		}
		slog.Info("executor registered", "executor", cfg.Name, "adapter", cfg.Adapter)
	}

	return errs
}

// Get retrieves a registered executor by name.
// Returns an error if no executor with that name exists.
func (r *ExecutorRegistry) Get(name string) (Executor, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, err := r.resolveExecutionLocked(name, ""); err != nil {
		return nil, err
	}
	return r.executors[name].executor, nil
}

// Create returns a freshly instantiated executor using the registered
// adapter factory and the stored config for the named executor. When
// modelOverride is non-empty it is applied only to this instance.
func (r *ExecutorRegistry) Create(name string, modelOverride string) (Executor, error) {
	r.mu.RLock()
	stage, err := r.resolveExecutionLocked(name, modelOverride)
	if err != nil {
		r.mu.RUnlock()
		return nil, err
	}
	entry := r.executors[name]
	factory, ok := r.factories[entry.config.Adapter]
	if !ok {
		r.mu.RUnlock()
		return nil, fmt.Errorf("adapter factory %q not found for executor %q", entry.config.Adapter, name)
	}
	cfg := entry.config
	cfg = cloneExecutorConfig(cfg)
	r.mu.RUnlock()

	cfg.Model, cfg.Options = stage.Model, maps.Clone(stage.Options)

	exec, err := factory(cloneExecutorConfig(cfg))
	if err != nil {
		return nil, fmt.Errorf("creating executor %q (adapter %q): %w", cfg.Name, cfg.Adapter, engineFactoryError(name, cfg.Adapter, err))
	}
	return exec, nil
}

// List returns metadata for the automatic executor inventory.
func (r *ExecutorRegistry) List() []ExecutorInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()

	infos := make([]ExecutorInfo, 0, len(r.executors))
	for _, entry := range r.executors {
		if !r.inventoryMemberLocked(entry.config.Name) {
			continue
		}
		infos = append(infos, ExecutorInfo{
			Name:           entry.config.Name,
			Adapter:        entry.config.Adapter,
			Model:          entry.config.Model,
			CostTier:       entry.config.CostTier,
			MaxConcurrent:  entry.config.MaxConcurrent,
			ActiveSessions: entry.activeSessions,
			Profile:        entry.config.Profile,
		})
	}
	return infos
}

// Available returns metadata for inventory executors that have free capacity
// (active sessions < max concurrent).
func (r *ExecutorRegistry) Available() []ExecutorInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var infos []ExecutorInfo
	for _, entry := range r.executors {
		if r.inventoryMemberLocked(entry.config.Name) && entry.activeSessions < entry.config.MaxConcurrent {
			infos = append(infos, ExecutorInfo{
				Name:           entry.config.Name,
				Adapter:        entry.config.Adapter,
				Model:          entry.config.Model,
				CostTier:       entry.config.CostTier,
				MaxConcurrent:  entry.config.MaxConcurrent,
				ActiveSessions: entry.activeSessions,
			})
		}
	}
	return infos
}

// AcquireSlot attempts a non-blocking acquire of a concurrency slot for the
// named executor. Returns an error if the executor is not found or is at capacity.
// Uses the per-executor semaphore for concurrency limiting.
func (r *ExecutorRegistry) AcquireSlot(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	entry, ok := r.executors[name]
	if !ok {
		return fmt.Errorf("executor %q not found", name)
	}
	if !entry.semaphore.TryAcquire() {
		return fmt.Errorf("executor %q at capacity (%d/%d)", name, entry.semaphore.Active(), entry.semaphore.Max())
	}
	wasAtCapacity := r.atCapacityLocked()
	entry.activeSessions++
	nowAtCapacity := r.atCapacityLocked()
	if !wasAtCapacity && nowAtCapacity {
		slog.Info("all executors at capacity", "executor_count", len(r.executors))
	}
	return nil
}

// ReleaseSlot decrements the active session count for the named executor
// and releases the semaphore slot, signaling any waiters blocked on capacity.
// If activeSessions is already 0 (double-release), the semaphore is not
// released to prevent channel overflow and potential deadlock.
func (r *ExecutorRegistry) ReleaseSlot(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	entry, ok := r.executors[name]
	if !ok {
		return
	}
	if entry.activeSessions == 0 {
		return // guard against double-release
	}

	wasAtCapacity := r.atCapacityLocked()
	entry.activeSessions--
	entry.semaphore.Release()
	nowAtCapacity := r.atCapacityLocked()
	if wasAtCapacity && !nowAtCapacity {
		slog.Info("executor capacity available", "executor", name,
			"active", entry.activeSessions, "max", entry.config.MaxConcurrent)
	}
}

// AtCapacity returns true when ALL inventory executors are at their
// MaxConcurrent limit, meaning no new work can be dispatched.
func (r *ExecutorRegistry) AtCapacity() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.atCapacityLocked()
}

// atCapacityLocked is the lock-free implementation of AtCapacity.
// Caller must hold r.mu (read or write).
func (r *ExecutorRegistry) atCapacityLocked() bool {
	if len(r.executors) == 0 {
		return true
	}
	for _, entry := range r.executors {
		if r.inventoryMemberLocked(entry.config.Name) && entry.activeSessions < entry.config.MaxConcurrent {
			return false
		}
	}
	return true
}

// CapacityNotify returns a channel that receives a value when any executor
// releases a slot. This enables backpressure: callers can select on this
// channel to wake up when capacity becomes available. The provided context
// ensures fan-in goroutines are cleaned up when the caller is done waiting.
//
// Implementation note: spawns one goroutine per inventory executor to fan-in
// their notification channels. This is acceptable because executor count is
// typically 2-3 (claude, codex, opencode) and goroutines are short-lived
// (cancelled when ctx expires or a notification fires).
func (r *ExecutorRegistry) CapacityNotify(ctx context.Context) <-chan struct{} {
	r.mu.RLock()
	defer r.mu.RUnlock()

	// Merge all per-executor notify channels into one.
	// Fan-in goroutines terminate when: (a) the first notification arrives
	// (via done channel), or (b) the caller's context is cancelled.
	merged := make(chan struct{}, 1)
	done := make(chan struct{})
	var closeOnce sync.Once
	for _, entry := range r.executors {
		if !r.inventoryMemberLocked(entry.config.Name) {
			continue
		}
		notifyCh := entry.semaphore.NotifyChan()
		go func(ch <-chan struct{}) {
			select {
			case <-ch:
				select {
				case merged <- struct{}{}:
				default:
				}
				closeOnce.Do(func() { close(done) })
			case <-done:
			case <-ctx.Done():
			}
		}(notifyCh)
	}
	return merged
}

// Scale adjusts the max_concurrent limit of the named executor at runtime.
// It validates that the executor exists, newMax >= 0, and newMax >= current
// active sessions. The original config MaxConcurrent is preserved for
// bounds-checking warnings. Scale changes are ephemeral (runtime only).
func (r *ExecutorRegistry) Scale(name string, newMax int) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	entry, ok := r.executors[name]
	if !ok {
		return fmt.Errorf("executor %q not found", name)
	}

	if newMax < 0 {
		return fmt.Errorf("max_concurrent must be non-negative, got %d", newMax)
	}

	if newMax < entry.activeSessions {
		return fmt.Errorf("cannot scale %q to %d: %d sessions currently active", name, newMax, entry.activeSessions)
	}

	oldMax := entry.config.MaxConcurrent
	configMax := entry.config.MaxConcurrent

	// Resize the semaphore.
	if err := entry.semaphore.Resize(newMax); err != nil {
		return fmt.Errorf("resizing semaphore for %q: %w", name, err)
	}

	// Update the config's MaxConcurrent to reflect the new runtime value.
	entry.config.MaxConcurrent = newMax

	if newMax > configMax {
		slog.Warn("executor scaled above config maximum",
			"executor", name, "new_max", newMax, "config_max", configMax)
	}

	slog.Info("executor pool scaled",
		"executor", name,
		"old_max", oldMax,
		"new_max", newMax,
		"active_sessions", entry.activeSessions,
	)

	return nil
}

// GetSemaphore returns the semaphore for the named executor, or nil if not found.
func (r *ExecutorRegistry) GetSemaphore(name string) *Semaphore {
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.executors[name]
	if !ok {
		return nil
	}
	return entry.semaphore
}

// FirstAvailable returns a free inventory executor in unspecified map order.
// This is a simple selection strategy; routing logic will be added in a later task.
func (r *ExecutorRegistry) FirstAvailable() (string, Executor, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, entry := range r.executors {
		if r.inventoryMemberLocked(entry.config.Name) && entry.activeSessions < entry.config.MaxConcurrent {
			return entry.config.Name, entry.executor, nil
		}
	}
	return "", nil, fmt.Errorf("no executors available")
}

func cloneExecutorConfig(cfg ExecutorConfig) ExecutorConfig {
	cfg.EnvAllowlist = slices.Clone(cfg.EnvAllowlist)
	cfg.Invocation = cfg.Invocation.Clone()
	cfg.Options = maps.Clone(cfg.Options)
	cfg.Args = append([]string(nil), cfg.Args...)
	return cfg
}

// CreateForExecution applies an already resolved, frozen invocation without
// mutating the registered legacy recipe.
func (r *ExecutorRegistry) CreateForExecution(name string, stage coreexecutor.StageExecution) (Executor, error) {
	r.mu.RLock()
	if _, err := r.resolveExecutionLocked(name, ""); err != nil {
		r.mu.RUnlock()
		return nil, err
	}
	entry := r.executors[name]
	cfg := cloneExecutorConfig(entry.config)
	factory := r.factories[cfg.Adapter]
	r.mu.RUnlock()
	if stage.Engine != name || stage.Adapter != cfg.Adapter || factory == nil {
		return nil, &coreexecutor.EngineUnavailableError{Engine: name, Adapter: stage.Adapter, Cause: fmt.Errorf("execution adapter binding mismatch")}
	}
	if len(stage.Options) > 0 && cfg.Adapter != "codex" && (IsRegisteredAdapter(cfg.Adapter) || cfg.Adapter == "stdio") {
		return nil, fmt.Errorf("adapter %q does not support invocation options", cfg.Adapter)
	}
	cfg.Model, cfg.Sandbox, cfg.WorkDir = stage.Model, stage.Sandbox, stage.WorkDir
	cfg.Options = maps.Clone(stage.Options)
	cfg.ExecutionTimeout = stage.ExecutionTimeout
	cfg.Invocation = &InvocationSettings{}
	if session := stage.Session; session != nil {
		cfg.Invocation.Session = &NativeSessionRequest{Directory: session.Directory, Principal: session.Principal, PortabilityScope: session.PortabilityScope, SourceRoot: session.SourceRoot, RunID: session.RunID, Resume: session.Resume}
	}
	instance, err := factory(cloneExecutorConfig(cfg))
	return instance, engineFactoryError(name, cfg.Adapter, err)
}
