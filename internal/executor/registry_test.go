package executor

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testFactory creates a MockExecutor, ignoring config details.
func testFactory(cfg ExecutorConfig) (Executor, error) {
	return NewMockExecutor(
		CompleteEvent{Action: ActionComplete, TaskID: "test"},
	), nil
}

func TestCodexAdapterRegistration(t *testing.T) {
	reg := NewExecutorRegistry()

	// Register codex adapter with a test factory (real factory requires binary on PATH).
	reg.RegisterAdapter("codex", testFactory)

	configs := []ExecutorConfig{
		{Name: "codex-main", Adapter: "codex", Model: "codex-mini", CostTier: "low", MaxConcurrent: 2},
	}

	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	exec, err := reg.Get("codex-main")
	if err != nil {
		t.Fatalf("Get(codex-main) returned error: %v", err)
	}
	if exec == nil {
		t.Fatal("Get(codex-main) returned nil executor")
	}

	// Verify it appears in list with correct metadata.
	infos := reg.List()
	var found bool
	for _, info := range infos {
		if info.Name == "codex-main" {
			found = true
			if info.Adapter != "codex" {
				t.Errorf("adapter = %q, want %q", info.Adapter, "codex")
			}
			if info.Model != "codex-mini" {
				t.Errorf("model = %q, want %q", info.Model, "codex-mini")
			}
			if info.CostTier != "low" {
				t.Errorf("cost_tier = %q, want %q", info.CostTier, "low")
			}
			if info.MaxConcurrent != 2 {
				t.Errorf("max_concurrent = %d, want %d", info.MaxConcurrent, 2)
			}
		}
	}
	if !found {
		t.Error("codex-main not found in registry list")
	}

	// Verify slot management works for codex adapter.
	if err := reg.AcquireSlot("codex-main"); err != nil {
		t.Fatalf("AcquireSlot failed: %v", err)
	}
	avail := reg.Available()
	var codexAvail bool
	for _, info := range avail {
		if info.Name == "codex-main" {
			codexAvail = true
			if info.ActiveSessions != 1 {
				t.Errorf("active_sessions = %d, want 1", info.ActiveSessions)
			}
		}
	}
	if !codexAvail {
		t.Error("codex-main should still be available (1/2 slots used)")
	}
	reg.ReleaseSlot("codex-main")
}

func TestRegistryLoadFromConfig(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)
	reg.RegisterAdapter("codex", testFactory)
	reg.RegisterAdapter("stdio", testFactory)

	configs := []ExecutorConfig{
		{Name: "primary", Adapter: "claude", Model: "sonnet", CostTier: "high", MaxConcurrent: 3},
		{Name: "secondary", Adapter: "codex", Model: "codex-mini", CostTier: "low", MaxConcurrent: 2},
		{Name: "custom", Adapter: "stdio", CostTier: "medium", MaxConcurrent: 1},
	}

	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	infos := reg.List()
	if len(infos) != 3 {
		t.Fatalf("expected 3 executors, got %d", len(infos))
	}

	// Verify each executor is retrievable.
	for _, name := range []string{"primary", "secondary", "custom"} {
		exec, err := reg.Get(name)
		if err != nil {
			t.Errorf("Get(%q) returned error: %v", name, err)
		}
		if exec == nil {
			t.Errorf("Get(%q) returned nil executor", name)
		}
	}
}

func TestRegistryLoadFromConfig_UnknownAdapter(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)

	configs := []ExecutorConfig{
		{Name: "bad", Adapter: "unknown", MaxConcurrent: 1},
	}

	err := reg.LoadFromConfig(configs)
	if err == nil {
		t.Fatal("expected error for unknown adapter, got nil")
	}
}

func TestRegistryGet(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)

	configs := []ExecutorConfig{
		{Name: "main", Adapter: "claude", MaxConcurrent: 2},
	}
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	// Existing executor.
	exec, err := reg.Get("main")
	if err != nil {
		t.Errorf("Get(main) returned error: %v", err)
	}
	if exec == nil {
		t.Error("Get(main) returned nil")
	}

	// Unknown name.
	_, err = reg.Get("nonexistent")
	if err == nil {
		t.Error("expected error for unknown executor name, got nil")
	}
}

type capturingFactoryExecutor struct {
	model string
}

func (e *capturingFactoryExecutor) Execute(_ context.Context, _ string, _ *Quest) (<-chan Event, error) {
	ch := make(chan Event)
	close(ch)
	return ch, nil
}

func TestRegistryCreateAppliesModelOverridePerInstance(t *testing.T) {
	reg := NewExecutorRegistry()

	var seen []string
	reg.RegisterAdapter("capture", func(cfg ExecutorConfig) (Executor, error) {
		seen = append(seen, cfg.Model)
		return &capturingFactoryExecutor{model: cfg.Model}, nil
	})

	if err := reg.LoadFromConfig([]ExecutorConfig{
		{Name: "opencode", Adapter: "capture", Model: "default-model", MaxConcurrent: 1},
	}); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	execWithOverride, err := reg.Create("opencode", "gemini-2.5-flash")
	if err != nil {
		t.Fatalf("Create with override failed: %v", err)
	}
	captured, ok := execWithOverride.(*capturingFactoryExecutor)
	if !ok {
		t.Fatalf("Create returned %T, want *capturingFactoryExecutor", execWithOverride)
	}
	if captured.model != "gemini-2.5-flash" {
		t.Fatalf("override model = %q, want %q", captured.model, "gemini-2.5-flash")
	}

	execDefault, err := reg.Create("opencode", "")
	if err != nil {
		t.Fatalf("Create without override failed: %v", err)
	}
	defaultCaptured, ok := execDefault.(*capturingFactoryExecutor)
	if !ok {
		t.Fatalf("Create returned %T, want *capturingFactoryExecutor", execDefault)
	}
	if defaultCaptured.model != "default-model" {
		t.Fatalf("default model = %q, want %q", defaultCaptured.model, "default-model")
	}

	if len(seen) != 3 {
		t.Fatalf("factory call count = %d, want 3 (load + two creates)", len(seen))
	}
	if seen[0] != "default-model" || seen[1] != "gemini-2.5-flash" || seen[2] != "default-model" {
		t.Fatalf("factory models = %#v, want [default-model gemini-2.5-flash default-model]", seen)
	}

	infos := reg.List()
	if len(infos) != 1 {
		t.Fatalf("List length = %d, want 1", len(infos))
	}
	if infos[0].Model != "default-model" {
		t.Fatalf("registered model = %q, want %q", infos[0].Model, "default-model")
	}
}

func TestRegistryAvailable(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)
	reg.RegisterAdapter("codex", testFactory)

	configs := []ExecutorConfig{
		{Name: "fast", Adapter: "claude", CostTier: "high", MaxConcurrent: 1},
		{Name: "cheap", Adapter: "codex", CostTier: "low", MaxConcurrent: 2},
	}
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	// Initially all should be available.
	avail := reg.Available()
	if len(avail) != 2 {
		t.Fatalf("expected 2 available executors, got %d", len(avail))
	}

	// Fill up "fast" (max_concurrent=1).
	if err := reg.AcquireSlot("fast"); err != nil {
		t.Fatalf("AcquireSlot(fast) failed: %v", err)
	}

	avail = reg.Available()
	if len(avail) != 1 {
		t.Fatalf("expected 1 available executor after filling fast, got %d", len(avail))
	}
	if avail[0].Name != "cheap" {
		t.Errorf("expected available executor to be 'cheap', got %q", avail[0].Name)
	}

	// Fill up "cheap" (max_concurrent=2).
	if err := reg.AcquireSlot("cheap"); err != nil {
		t.Fatalf("AcquireSlot(cheap) 1 failed: %v", err)
	}
	if err := reg.AcquireSlot("cheap"); err != nil {
		t.Fatalf("AcquireSlot(cheap) 2 failed: %v", err)
	}

	avail = reg.Available()
	if len(avail) != 0 {
		t.Fatalf("expected 0 available executors, got %d", len(avail))
	}

	// Trying to acquire beyond capacity should fail.
	err := reg.AcquireSlot("cheap")
	if err == nil {
		t.Error("expected error acquiring slot beyond capacity, got nil")
	}

	// Release a slot and verify availability returns.
	reg.ReleaseSlot("fast")
	avail = reg.Available()
	if len(avail) != 1 {
		t.Fatalf("expected 1 available after release, got %d", len(avail))
	}
}

func TestRegistryFirstAvailable(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)

	configs := []ExecutorConfig{
		{Name: "solo", Adapter: "claude", MaxConcurrent: 1},
	}
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	name, exec, err := reg.FirstAvailable()
	if err != nil {
		t.Fatalf("FirstAvailable failed: %v", err)
	}
	if name != "solo" {
		t.Errorf("expected name 'solo', got %q", name)
	}
	if exec == nil {
		t.Error("expected non-nil executor")
	}

	// Fill capacity.
	if err := reg.AcquireSlot("solo"); err != nil {
		t.Fatalf("AcquireSlot failed: %v", err)
	}

	_, _, err = reg.FirstAvailable()
	if err == nil {
		t.Error("expected error when no executors available, got nil")
	}
}

func TestPerExecutorConcurrencyLimit(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)
	reg.RegisterAdapter("codex", testFactory)

	configs := []ExecutorConfig{
		{Name: "fast", Adapter: "claude", MaxConcurrent: 2},
		{Name: "cheap", Adapter: "codex", MaxConcurrent: 1},
	}
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	// Acquire up to max on "fast" (2 slots).
	if err := reg.AcquireSlot("fast"); err != nil {
		t.Fatalf("AcquireSlot(fast) 1: %v", err)
	}
	if err := reg.AcquireSlot("fast"); err != nil {
		t.Fatalf("AcquireSlot(fast) 2: %v", err)
	}

	// Third acquire on "fast" must fail — at capacity.
	if err := reg.AcquireSlot("fast"); err == nil {
		t.Error("expected error acquiring 3rd slot on fast (max=2), got nil")
	}

	// "cheap" should still have capacity (independent semaphore).
	if err := reg.AcquireSlot("cheap"); err != nil {
		t.Fatalf("AcquireSlot(cheap) should succeed: %v", err)
	}

	// "cheap" now at capacity.
	if err := reg.AcquireSlot("cheap"); err == nil {
		t.Error("expected error acquiring 2nd slot on cheap (max=1), got nil")
	}

	// Release one on "fast" — should be acquirable again.
	reg.ReleaseSlot("fast")
	if err := reg.AcquireSlot("fast"); err != nil {
		t.Fatalf("AcquireSlot(fast) after release should succeed: %v", err)
	}

	// Verify semaphore state is consistent with active sessions.
	sem := reg.GetSemaphore("fast")
	if sem == nil {
		t.Fatal("GetSemaphore(fast) returned nil")
	}
	if sem.Available() != 0 {
		t.Errorf("fast semaphore available = %d, want 0 (both slots acquired)", sem.Available())
	}
	if sem.Max() != 2 {
		t.Errorf("fast semaphore max = %d, want 2", sem.Max())
	}
}

func TestAtCapacityAllFull(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)
	reg.RegisterAdapter("codex", testFactory)

	configs := []ExecutorConfig{
		{Name: "exec-a", Adapter: "claude", MaxConcurrent: 1},
		{Name: "exec-b", Adapter: "codex", MaxConcurrent: 2},
	}
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	// Initially not at capacity.
	if reg.AtCapacity() {
		t.Error("AtCapacity() should be false initially")
	}

	// Fill exec-a (1/1).
	if err := reg.AcquireSlot("exec-a"); err != nil {
		t.Fatalf("AcquireSlot(exec-a): %v", err)
	}
	// exec-b still has capacity.
	if reg.AtCapacity() {
		t.Error("AtCapacity() should be false when exec-b has capacity")
	}

	// Fill exec-b (2/2).
	if err := reg.AcquireSlot("exec-b"); err != nil {
		t.Fatalf("AcquireSlot(exec-b) 1: %v", err)
	}
	if err := reg.AcquireSlot("exec-b"); err != nil {
		t.Fatalf("AcquireSlot(exec-b) 2: %v", err)
	}

	// Now all executors at capacity.
	if !reg.AtCapacity() {
		t.Error("AtCapacity() should be true when all executors are full")
	}

	// Release one slot on exec-b — no longer at capacity.
	reg.ReleaseSlot("exec-b")
	if reg.AtCapacity() {
		t.Error("AtCapacity() should be false after releasing exec-b slot")
	}

	// Empty registry is considered at capacity.
	emptyReg := NewExecutorRegistry()
	if !emptyReg.AtCapacity() {
		t.Error("AtCapacity() should be true for empty registry")
	}
}

func TestSemaphoreReleaseOnFailure(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)

	configs := []ExecutorConfig{
		{Name: "worker", Adapter: "claude", MaxConcurrent: 2},
	}
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	// Acquire both slots.
	if err := reg.AcquireSlot("worker"); err != nil {
		t.Fatalf("AcquireSlot 1: %v", err)
	}
	if err := reg.AcquireSlot("worker"); err != nil {
		t.Fatalf("AcquireSlot 2: %v", err)
	}

	// At capacity now.
	if !reg.AtCapacity() {
		t.Fatal("expected at capacity after acquiring both slots")
	}

	// Simulate failure: release one slot (as would happen on dispatch error).
	reg.ReleaseSlot("worker")

	// Should no longer be at capacity.
	if reg.AtCapacity() {
		t.Error("AtCapacity() should be false after ReleaseSlot")
	}

	// Semaphore should reflect released slot.
	sem := reg.GetSemaphore("worker")
	if sem.Available() != 1 {
		t.Errorf("semaphore available = %d, want 1", sem.Available())
	}

	// Can acquire again after release.
	if err := reg.AcquireSlot("worker"); err != nil {
		t.Fatalf("AcquireSlot after release should succeed: %v", err)
	}

	// Test concurrent acquire/release is safe.
	reg2 := NewExecutorRegistry()
	reg2.RegisterAdapter("claude", testFactory)
	if err := reg2.LoadFromConfig([]ExecutorConfig{
		{Name: "pool", Adapter: "claude", MaxConcurrent: 5},
	}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	var wg sync.WaitGroup
	var acquireCount atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := reg2.AcquireSlot("pool"); err == nil {
				acquireCount.Add(1)
				time.Sleep(time.Millisecond)
				reg2.ReleaseSlot("pool")
			}
		}()
	}
	wg.Wait()

	// All 20 goroutines should have eventually acquired a slot.
	if acquireCount.Load() < 5 {
		t.Errorf("expected at least 5 successful acquires, got %d", acquireCount.Load())
	}

	// After all releases, semaphore should be fully available.
	sem2 := reg2.GetSemaphore("pool")
	if sem2.Available() != 5 {
		t.Errorf("semaphore available = %d, want 5 after all releases", sem2.Available())
	}
}

func TestRegistryScale(t *testing.T) {
	t.Run("scale_up", func(t *testing.T) {
		reg := NewExecutorRegistry()
		reg.RegisterAdapter("claude", testFactory)
		if err := reg.LoadFromConfig([]ExecutorConfig{
			{Name: "test-exec", Adapter: "claude", MaxConcurrent: 2},
		}); err != nil {
			t.Fatalf("LoadFromConfig: %v", err)
		}

		err := reg.Scale("test-exec", 5)
		if err != nil {
			t.Fatalf("Scale: %v", err)
		}

		infos := reg.List()
		for _, info := range infos {
			if info.Name == "test-exec" {
				if info.MaxConcurrent != 5 {
					t.Errorf("MaxConcurrent = %d, want 5", info.MaxConcurrent)
				}
			}
		}

		// Should be able to acquire 5 slots.
		for i := 0; i < 5; i++ {
			if err := reg.AcquireSlot("test-exec"); err != nil {
				t.Fatalf("AcquireSlot %d: %v", i, err)
			}
		}

		// 6th should fail.
		if err := reg.AcquireSlot("test-exec"); err == nil {
			t.Error("expected error acquiring 6th slot after scaling to 5")
		}
	})

	t.Run("scale_down", func(t *testing.T) {
		reg := NewExecutorRegistry()
		reg.RegisterAdapter("claude", testFactory)
		if err := reg.LoadFromConfig([]ExecutorConfig{
			{Name: "test-exec", Adapter: "claude", MaxConcurrent: 5},
		}); err != nil {
			t.Fatalf("LoadFromConfig: %v", err)
		}

		err := reg.Scale("test-exec", 2)
		if err != nil {
			t.Fatalf("Scale: %v", err)
		}

		infos := reg.List()
		for _, info := range infos {
			if info.Name == "test-exec" {
				if info.MaxConcurrent != 2 {
					t.Errorf("MaxConcurrent = %d, want 2", info.MaxConcurrent)
				}
			}
		}

		// Should only be able to acquire 2 slots.
		for i := 0; i < 2; i++ {
			if err := reg.AcquireSlot("test-exec"); err != nil {
				t.Fatalf("AcquireSlot %d: %v", i, err)
			}
		}

		if err := reg.AcquireSlot("test-exec"); err == nil {
			t.Error("expected error acquiring 3rd slot after scaling to 2")
		}
	})

	t.Run("scale_to_zero", func(t *testing.T) {
		reg := NewExecutorRegistry()
		reg.RegisterAdapter("claude", testFactory)
		if err := reg.LoadFromConfig([]ExecutorConfig{
			{Name: "test-exec", Adapter: "claude", MaxConcurrent: 3},
		}); err != nil {
			t.Fatalf("LoadFromConfig: %v", err)
		}

		err := reg.Scale("test-exec", 0)
		if err != nil {
			t.Fatalf("Scale: %v", err)
		}

		if err := reg.AcquireSlot("test-exec"); err == nil {
			t.Error("expected error acquiring slot after scaling to 0")
		}
	})

	t.Run("scale_not_found", func(t *testing.T) {
		reg := NewExecutorRegistry()
		reg.RegisterAdapter("claude", testFactory)
		if err := reg.LoadFromConfig([]ExecutorConfig{
			{Name: "test-exec", Adapter: "claude", MaxConcurrent: 2},
		}); err != nil {
			t.Fatalf("LoadFromConfig: %v", err)
		}

		err := reg.Scale("nonexistent", 5)
		if err == nil {
			t.Fatal("expected error for nonexistent executor")
		}
	})

	t.Run("scale_negative", func(t *testing.T) {
		reg := NewExecutorRegistry()
		reg.RegisterAdapter("claude", testFactory)
		if err := reg.LoadFromConfig([]ExecutorConfig{
			{Name: "test-exec", Adapter: "claude", MaxConcurrent: 2},
		}); err != nil {
			t.Fatalf("LoadFromConfig: %v", err)
		}

		err := reg.Scale("test-exec", -1)
		if err == nil {
			t.Fatal("expected error for negative value")
		}
	})

	t.Run("scale_noop", func(t *testing.T) {
		reg := NewExecutorRegistry()
		reg.RegisterAdapter("claude", testFactory)
		if err := reg.LoadFromConfig([]ExecutorConfig{
			{Name: "test-exec", Adapter: "claude", MaxConcurrent: 3},
		}); err != nil {
			t.Fatalf("LoadFromConfig: %v", err)
		}

		err := reg.Scale("test-exec", 3)
		if err != nil {
			t.Fatalf("Scale to same value: %v", err)
		}
	})
}

func TestScaleBelowActive(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)
	if err := reg.LoadFromConfig([]ExecutorConfig{
		{Name: "test-exec", Adapter: "claude", MaxConcurrent: 5},
	}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	// Acquire 3 slots.
	for i := 0; i < 3; i++ {
		if err := reg.AcquireSlot("test-exec"); err != nil {
			t.Fatalf("AcquireSlot %d: %v", i, err)
		}
	}

	// Should fail: trying to scale below active count.
	err := reg.Scale("test-exec", 2)
	if err == nil {
		t.Fatal("expected error scaling below active session count")
	}

	// Should succeed: scaling to exactly active count.
	err = reg.Scale("test-exec", 3)
	if err != nil {
		t.Fatalf("Scale to active count: %v", err)
	}

	// No more slots should be available.
	if err := reg.AcquireSlot("test-exec"); err == nil {
		t.Error("expected error: should be at capacity after scaling to active count")
	}

	// Release one and try to acquire again.
	reg.ReleaseSlot("test-exec")
	if err := reg.AcquireSlot("test-exec"); err != nil {
		t.Fatalf("AcquireSlot after release: %v", err)
	}
}

func TestListReturnsProfile(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)

	profile := &ExecutorProfile{
		Provider:      "anthropic",
		CostTier:      "high",
		ContextWindow: 200000,
		Strengths:     []string{"coding", "analysis"},
		Description:   "Primary coding executor",
	}

	configs := []ExecutorConfig{
		{
			Name:          "with-profile",
			Adapter:       "claude",
			Model:         "sonnet",
			CostTier:      "high",
			MaxConcurrent: 2,
			Profile:       profile,
		},
		{
			Name:          "without-profile",
			Adapter:       "claude",
			Model:         "haiku",
			CostTier:      "low",
			MaxConcurrent: 1,
		},
	}

	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig failed: %v", err)
	}

	infos := reg.List()
	var foundWith, foundWithout bool
	for _, info := range infos {
		switch info.Name {
		case "with-profile":
			foundWith = true
			if info.Profile == nil {
				t.Fatal("expected Profile to be set on 'with-profile' executor")
			}
			if info.Profile.Provider != "anthropic" {
				t.Errorf("Profile.Provider = %q, want %q", info.Profile.Provider, "anthropic")
			}
			if info.Profile.ContextWindow != 200000 {
				t.Errorf("Profile.ContextWindow = %d, want %d", info.Profile.ContextWindow, 200000)
			}
			if len(info.Profile.Strengths) != 2 {
				t.Errorf("Profile.Strengths length = %d, want 2", len(info.Profile.Strengths))
			}
			if info.Profile.Description != "Primary coding executor" {
				t.Errorf("Profile.Description = %q, want %q", info.Profile.Description, "Primary coding executor")
			}
		case "without-profile":
			foundWithout = true
			if info.Profile != nil {
				t.Errorf("expected Profile to be nil on 'without-profile' executor, got %+v", info.Profile)
			}
		}
	}
	if !foundWith {
		t.Error("'with-profile' executor not found in List()")
	}
	if !foundWithout {
		t.Error("'without-profile' executor not found in List()")
	}
}

func TestSemaphoreResize(t *testing.T) {
	t.Run("grow", func(t *testing.T) {
		s := NewSemaphore(2)
		if err := s.Resize(5); err != nil {
			t.Fatalf("Resize: %v", err)
		}
		if s.Max() != 5 {
			t.Errorf("Max = %d, want 5", s.Max())
		}
		if s.Available() != 5 {
			t.Errorf("Available = %d, want 5", s.Available())
		}
	})

	t.Run("shrink", func(t *testing.T) {
		s := NewSemaphore(5)
		if err := s.Resize(2); err != nil {
			t.Fatalf("Resize: %v", err)
		}
		if s.Max() != 2 {
			t.Errorf("Max = %d, want 2", s.Max())
		}
		if s.Available() != 2 {
			t.Errorf("Available = %d, want 2", s.Available())
		}
	})

	t.Run("shrink_with_active", func(t *testing.T) {
		s := NewSemaphore(5)
		s.TryAcquire() // 1 active
		s.TryAcquire() // 2 active

		if err := s.Resize(3); err != nil {
			t.Fatalf("Resize: %v", err)
		}
		if s.Max() != 3 {
			t.Errorf("Max = %d, want 3", s.Max())
		}
		if s.Available() != 1 {
			t.Errorf("Available = %d, want 1", s.Available())
		}
		if s.Active() != 2 {
			t.Errorf("Active = %d, want 2", s.Active())
		}
	})

	t.Run("below_active_rejected", func(t *testing.T) {
		s := NewSemaphore(5)
		s.TryAcquire()
		s.TryAcquire()
		s.TryAcquire()

		err := s.Resize(2)
		if err == nil {
			t.Fatal("expected error resizing below active count")
		}
	})

	t.Run("negative_rejected", func(t *testing.T) {
		s := NewSemaphore(3)
		err := s.Resize(-1)
		if err == nil {
			t.Fatal("expected error for negative capacity")
		}
	})
}

func TestSemaphoreNotification(t *testing.T) {
	sem := NewSemaphore(1)

	// Acquire the only slot.
	if !sem.TryAcquire() {
		t.Fatal("TryAcquire should succeed on fresh semaphore")
	}

	// Second acquire should fail.
	if sem.TryAcquire() {
		t.Fatal("TryAcquire should fail when at capacity")
	}

	// Get notify channel before release.
	notifyCh := sem.NotifyChan()

	// Release in a goroutine.
	go func() {
		time.Sleep(10 * time.Millisecond)
		sem.Release()
	}()

	// Should be notified when release happens.
	select {
	case <-notifyCh:
		// Success — notification received.
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for semaphore notification")
	}

	// Should be acquirable again.
	if !sem.TryAcquire() {
		t.Fatal("TryAcquire should succeed after release")
	}
}

// failingFactory always returns an error, simulating a missing binary.
func failingFactory(cfg ExecutorConfig) (Executor, error) {
	return nil, fmt.Errorf("binary %q not found", cfg.Adapter)
}

func TestLoadFromConfigBestEffort_PartialSuccess(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)
	reg.RegisterAdapter("codex", failingFactory)

	errs := reg.LoadFromConfigBestEffort([]ExecutorConfig{
		{Name: "claude-main", Adapter: "claude", MaxConcurrent: 1},
		{Name: "codex-main", Adapter: "codex", MaxConcurrent: 1},
	})

	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d: %v", len(errs), errs)
	}

	// Claude should be registered.
	exec, err := reg.Get("claude-main")
	if err != nil {
		t.Fatalf("Get claude-main: %v", err)
	}
	if exec == nil {
		t.Fatal("expected non-nil executor for claude-main")
	}

	// Codex should not be registered.
	_, err = reg.Get("codex-main")
	if err == nil {
		t.Fatal("expected error for codex-main, got nil")
	}
}

func TestLoadFromConfigBestEffort_AllFailing(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("codex", failingFactory)

	errs := reg.LoadFromConfigBestEffort([]ExecutorConfig{
		{Name: "codex-1", Adapter: "codex", MaxConcurrent: 1},
		{Name: "codex-2", Adapter: "codex", MaxConcurrent: 1},
	})

	if len(errs) != 2 {
		t.Fatalf("expected 2 errors, got %d: %v", len(errs), errs)
	}

	infos := reg.List()
	if len(infos) != 0 {
		t.Fatalf("expected 0 registered executors, got %d", len(infos))
	}
}

func TestLoadFromConfigBestEffort_GetAfterPartialFailure(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)
	reg.RegisterAdapter("codex", failingFactory)
	reg.RegisterAdapter("stdio", testFactory)

	errs := reg.LoadFromConfigBestEffort([]ExecutorConfig{
		{Name: "claude-main", Adapter: "claude", MaxConcurrent: 1},
		{Name: "codex-main", Adapter: "codex", MaxConcurrent: 1},
		{Name: "stdio-main", Adapter: "stdio", MaxConcurrent: 1},
	})

	if len(errs) != 1 {
		t.Fatalf("expected 1 error, got %d: %v", len(errs), errs)
	}

	// Both successful executors should be queryable.
	for _, name := range []string{"claude-main", "stdio-main"} {
		exec, err := reg.Get(name)
		if err != nil {
			t.Errorf("Get %s: %v", name, err)
		}
		if exec == nil {
			t.Errorf("expected non-nil executor for %s", name)
		}
	}
}

func TestListIncludesProfile(t *testing.T) {
	reg := NewExecutorRegistry()
	reg.RegisterAdapter("claude", testFactory)

	profile := &ExecutorProfile{
		Provider:      "anthropic",
		CostTier:      "high",
		ContextWindow: 200000,
		Strengths:     []string{"implementation", "design"},
		Description:   "Test profile description",
	}

	if err := reg.LoadFromConfig([]ExecutorConfig{
		{Name: "claude-main", Adapter: "claude", MaxConcurrent: 1, Profile: profile},
	}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}

	infos := reg.List()
	if len(infos) != 1 {
		t.Fatalf("expected 1 executor, got %d", len(infos))
	}

	got := infos[0].Profile
	if got == nil {
		t.Fatal("expected non-nil Profile in ExecutorInfo")
	}
	if got.Provider != "anthropic" {
		t.Errorf("Provider = %q, want %q", got.Provider, "anthropic")
	}
	if got.CostTier != "high" {
		t.Errorf("CostTier = %q, want %q", got.CostTier, "high")
	}
	if got.ContextWindow != 200000 {
		t.Errorf("ContextWindow = %d, want %d", got.ContextWindow, 200000)
	}
	if len(got.Strengths) != 2 {
		t.Errorf("Strengths len = %d, want 2", len(got.Strengths))
	}
	if got.Description != "Test profile description" {
		t.Errorf("Description = %q, want %q", got.Description, "Test profile description")
	}
}
