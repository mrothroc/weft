package executor

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/knowledge"
)

type fakeContextProvider struct {
	result  *knowledge.ContextResult
	handler func(context.Context, knowledge.ContextOp) (*knowledge.ContextResult, error)
	err     error
	sleep   time.Duration

	mu    sync.Mutex
	calls int
	ops   []knowledge.ContextOp
}

var _ knowledge.ContextReader = (*fakeContextProvider)(nil)

func (p *fakeContextProvider) Context(ctx context.Context, op knowledge.ContextOp) (*knowledge.ContextResult, error) {
	p.mu.Lock()
	p.calls++
	p.ops = append(p.ops, op)
	p.mu.Unlock()

	if p.sleep > 0 {
		select {
		case <-time.After(p.sleep):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.err != nil {
		return nil, p.err
	}
	if p.handler != nil {
		return p.handler(ctx, op)
	}
	return p.result, nil
}

func (p *fakeContextProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *fakeContextProvider) capturedOps() []knowledge.ContextOp {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]knowledge.ContextOp, len(p.ops))
	copy(out, p.ops)
	return out
}

type hookStaticHydrator struct {
	quest *Quest
	err   error
}

func (h *hookStaticHydrator) Hydrate(context.Context, map[string]any) (*Quest, error) {
	return h.quest, h.err
}

func warnLogger(t *testing.T) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})
	return slog.New(handler), &buf
}

func knowledgeIDs(items []knowledge.ContextItem) map[string]knowledge.ContextItem {
	out := make(map[string]knowledge.ContextItem, len(items))
	for _, item := range items {
		out[item.ID] = item
	}
	return out
}

func TestContextHook_EmptyProvidersNoOp(t *testing.T) {
	t.Run("empty providers", func(t *testing.T) {
		quest := &Quest{
			Context: ExecutionContext{
				Knowledge: []knowledge.ContextItem{{ID: "existing"}},
			},
		}
		hook, err := NewContextHook(nil)
		if err != nil {
			t.Fatalf("NewContextHook: %v", err)
		}

		if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
			t.Fatalf("Enrich: %v", err)
		}
		if len(quest.Context.Knowledge) != 1 || quest.Context.Knowledge[0].ID != "existing" {
			t.Fatalf("knowledge mutated: %+v", quest.Context.Knowledge)
		}
	})

	t.Run("empty requests", func(t *testing.T) {
		provider := &fakeContextProvider{
			result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "k1"}}},
		}
		quest := &Quest{}
		hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}})
		if err != nil {
			t.Fatalf("NewContextHook: %v", err)
		}

		if err := hook.Enrich(context.Background(), quest, nil); err != nil {
			t.Fatalf("Enrich: %v", err)
		}
		if len(quest.Context.Knowledge) != 0 {
			t.Fatalf("knowledge mutated: %+v", quest.Context.Knowledge)
		}
		if provider.callCount() != 0 {
			t.Fatalf("provider calls = %d, want 0", provider.callCount())
		}
	})
}

func TestContextHook_SingleProviderSuccess(t *testing.T) {
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{
			Items: []knowledge.ContextItem{
				{ID: "k1", Kind: "signal", Title: "One", Summary: "first"},
				{ID: "k2", Kind: "signal", Title: "Two", Summary: "second", Metadata: map[string]any{"source_hint": "kept"}},
			},
		},
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 2 {
		t.Fatalf("knowledge count = %d, want 2", len(quest.Context.Knowledge))
	}
	for _, item := range quest.Context.Knowledge {
		if got := item.Metadata[providerAttributionMetaKey]; got != "alpha" {
			t.Fatalf("provider metadata for %s = %v, want alpha", item.ID, got)
		}
	}
	if got := quest.Context.Knowledge[1].Metadata["source_hint"]; got != "kept" {
		t.Fatalf("metadata source_hint = %v, want kept", got)
	}
}

// TestContextHook_DoesNotMutateProviderMetadata regression-tests the MEDIUM
// finding from PR #402 code review: providers may return cached or shared
// ContextItem values whose Metadata map is reused across calls. The hook
// must NOT stamp providerAttributionMetaKey onto the provider's original
// map — it must clone first. We verify by handing the provider a shared
// metadata map, calling Enrich, then confirming the original map is
// unchanged (no "__provider" key) while the quest's appended item DOES
// carry the attribution.
func TestContextHook_DoesNotMutateProviderMetadata(t *testing.T) {
	shared := map[string]any{"source_hint": "kept"}
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{
			Items: []knowledge.ContextItem{
				{ID: "k1", Kind: "signal", Title: "One", Summary: "first", Metadata: shared},
			},
		},
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if _, present := shared[providerAttributionMetaKey]; present {
		t.Fatalf("provider's original metadata map was mutated with %q", providerAttributionMetaKey)
	}
	if len(shared) != 1 {
		t.Fatalf("provider's original metadata map size = %d, want 1 (mutation occurred)", len(shared))
	}
	if got := quest.Context.Knowledge[0].Metadata[providerAttributionMetaKey]; got != "alpha" {
		t.Fatalf("appended item missing attribution: got %v", got)
	}
	if got := quest.Context.Knowledge[0].Metadata["source_hint"]; got != "kept" {
		t.Fatalf("appended item lost provider metadata: got %v", got)
	}
}

func TestContextHook_FanOutAcrossProviders(t *testing.T) {
	alpha := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "a1", Kind: "alpha"}}},
	}
	beta := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "b1", Kind: "beta"}}},
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{
		{Name: "alpha", Provider: alpha},
		{Name: "beta", Provider: beta},
	})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	items := knowledgeIDs(quest.Context.Knowledge)
	if _, ok := items["a1"]; !ok {
		t.Fatalf("missing alpha item: %+v", quest.Context.Knowledge)
	}
	if _, ok := items["b1"]; !ok {
		t.Fatalf("missing beta item: %+v", quest.Context.Knowledge)
	}
	if alpha.callCount() != 1 || beta.callCount() != 1 {
		t.Fatalf("provider calls alpha=%d beta=%d, want 1/1", alpha.callCount(), beta.callCount())
	}
}

func TestContextHook_SourceTargetedRouting(t *testing.T) {
	alpha := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "a1"}}},
	}
	beta := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "b1"}}},
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{
		{Name: "alpha", Provider: alpha},
		{Name: "beta", Provider: beta},
	})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Source: "alpha", Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if alpha.callCount() != 1 {
		t.Fatalf("alpha calls = %d, want 1", alpha.callCount())
	}
	if beta.callCount() != 0 {
		t.Fatalf("beta calls = %d, want 0", beta.callCount())
	}
	if len(quest.Context.Knowledge) != 1 || quest.Context.Knowledge[0].ID != "a1" {
		t.Fatalf("knowledge = %+v, want alpha item only", quest.Context.Knowledge)
	}
}

func TestContextHook_PerProviderTimeoutOverride(t *testing.T) {
	logger, logs := warnLogger(t)
	fast := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "fast"}}},
	}
	slow := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "slow"}}},
		sleep:  200 * time.Millisecond,
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{
		{Name: "fast", Provider: fast},
		{Name: "slow", Provider: slow, Timeout: 20 * time.Millisecond},
	}, WithLogger(logger))
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 1 || quest.Context.Knowledge[0].ID != "fast" {
		t.Fatalf("knowledge = %+v, want fast item only", quest.Context.Knowledge)
	}
	if !strings.Contains(logs.String(), "provider timeout") || !strings.Contains(logs.String(), "slow") {
		t.Fatalf("expected slow timeout WARN, got %q", logs.String())
	}
}

func TestContextHook_DefaultTimeout(t *testing.T) {
	logger, logs := warnLogger(t)
	slow := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "slow"}}},
		sleep:  200 * time.Millisecond,
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{
		{Name: "slow", Provider: slow},
	}, WithDefaultTimeout(20*time.Millisecond), WithLogger(logger))
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 0 {
		t.Fatalf("knowledge = %+v, want empty", quest.Context.Knowledge)
	}
	if !strings.Contains(logs.String(), "provider timeout") || !strings.Contains(logs.String(), "slow") {
		t.Fatalf("expected timeout WARN, got %q", logs.String())
	}
}

func TestContextHook_ProviderError(t *testing.T) {
	logger, logs := warnLogger(t)
	provider := &fakeContextProvider{err: errors.New("boom")}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}}, WithLogger(logger))
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 0 {
		t.Fatalf("knowledge = %+v, want empty", quest.Context.Knowledge)
	}
	if !strings.Contains(logs.String(), "provider error") || !strings.Contains(logs.String(), "boom") {
		t.Fatalf("expected provider error WARN, got %q", logs.String())
	}
}

func TestContextHook_ParentCancellation_LogsAtDebug(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "slow"}}},
		sleep:  50 * time.Millisecond,
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{
		{Name: "slow", Provider: provider},
	}, WithLogger(logger))
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := hook.Enrich(ctx, quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 0 {
		t.Fatalf("knowledge = %+v, want empty", quest.Context.Knowledge)
	}
	if strings.Contains(logs.String(), "provider timeout") {
		t.Fatalf("unexpected timeout log: %q", logs.String())
	}
	if strings.Contains(logs.String(), "provider error") {
		t.Fatalf("unexpected provider error log: %q", logs.String())
	}
	if logs.String() != "" {
		t.Fatalf("logs = %q, want empty", logs.String())
	}
}

func TestContextHook_MalformedItemDropped(t *testing.T) {
	logger, logs := warnLogger(t)
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{
			Items: []knowledge.ContextItem{
				{ID: "valid", Kind: "signal"},
				{Kind: "signal", Title: "missing id"},
			},
		},
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}}, WithLogger(logger))
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 1 || quest.Context.Knowledge[0].ID != "valid" {
		t.Fatalf("knowledge = %+v, want only valid item", quest.Context.Knowledge)
	}
	if !strings.Contains(logs.String(), "malformed item dropped") || !strings.Contains(logs.String(), "empty id") {
		t.Fatalf("expected malformed item WARN, got %q", logs.String())
	}
}

func TestContextHook_Dedup(t *testing.T) {
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{
			{ID: "same", Summary: "first"},
			{ID: "same", Summary: "second"},
		}},
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{{Name: "dedup", Provider: provider}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "subject-1"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 1 {
		t.Fatalf("knowledge count = %d, want 1: %+v", len(quest.Context.Knowledge), quest.Context.Knowledge)
	}
	if provider.callCount() != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.callCount())
	}
	if got := quest.Context.Knowledge[0].Summary; got != "first" {
		t.Fatalf("kept summary = %q, want first", got)
	}
}

func TestContextHook_RejectsDuplicateProviderNames(t *testing.T) {
	first := &fakeContextProvider{}
	second := &fakeContextProvider{}

	hook, err := NewContextHook([]ContextProvider{
		{Name: "dup", Provider: first},
		{Name: "dup", Provider: second},
	})
	if err == nil {
		t.Fatalf("NewContextHook duplicate names err = nil, want error")
	}
	if hook != nil {
		t.Fatalf("NewContextHook duplicate names hook = %#v, want nil", hook)
	}
	if !strings.Contains(err.Error(), "duplicate provider name") || !strings.Contains(err.Error(), "dup") {
		t.Fatalf("duplicate name error = %q, want provider name detail", err.Error())
	}
}

func TestContextHook_RejectsEmptyProviderName(t *testing.T) {
	hook, err := NewContextHook([]ContextProvider{{Provider: &fakeContextProvider{}}})
	if err == nil {
		t.Fatalf("NewContextHook empty name err = nil, want error")
	}
	if hook != nil {
		t.Fatalf("NewContextHook empty name hook = %#v, want nil", hook)
	}
	if !strings.Contains(err.Error(), "non-empty") {
		t.Fatalf("empty name error = %q, want non-empty detail", err.Error())
	}
}

func TestContextHook_MetadataMerge(t *testing.T) {
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "k1"}}},
	}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{
		Subject:  "subject-1",
		Relation: knowledge.RelationInfluences,
		Evidence: []string{"e1"},
		Topic:    "topic-1",
		Kind:     "signal",
		Metadata: map[string]any{"foo": "bar"},
	}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	ops := provider.capturedOps()
	if len(ops) != 1 {
		t.Fatalf("captured ops = %d, want 1", len(ops))
	}
	op := ops[0]
	if op.Topic != "topic-1" || op.Subject != "subject-1" || op.Kind != "signal" {
		t.Fatalf("op = %+v, want topic/subject/kind copied", op)
	}
	if got := op.Metadata["foo"]; got != "bar" {
		t.Fatalf("metadata foo = %v, want bar", got)
	}
	if got := op.Metadata["relation"]; got != knowledge.RelationInfluences {
		t.Fatalf("metadata relation = %v, want %s", got, knowledge.RelationInfluences)
	}
	evidence, ok := op.Metadata["evidence"].([]string)
	if !ok {
		t.Fatalf("metadata evidence type = %T, want []string", op.Metadata["evidence"])
	}
	if len(evidence) != 1 || evidence[0] != "e1" {
		t.Fatalf("metadata evidence = %+v, want [e1]", evidence)
	}
}

func TestContextHook_ConcurrentRequestFanout(t *testing.T) {
	fakes := make([]*fakeContextProvider, 0, 3)
	providers := make([]ContextProvider, 0, 3)
	for _, name := range []string{"a", "b", "c"} {
		fake := &fakeContextProvider{
			result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: name}}},
			sleep:  100 * time.Millisecond,
		}
		fakes = append(fakes, fake)
		providers = append(providers, ContextProvider{Name: name, Provider: fake})
	}
	hook, err := NewContextHook(providers)
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}
	quest := &Quest{}
	requests := []ContextRequest{
		{Subject: "subject-0"},
		{Subject: "subject-1"},
		{Subject: "subject-2"},
	}

	start := time.Now()
	if err := hook.Enrich(context.Background(), quest, requests); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 80*time.Millisecond {
		t.Fatalf("Enrich elapsed = %s, want provider sleeps to run", elapsed)
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("Enrich elapsed = %s, want concurrent request fanout under 300ms", elapsed)
	}
	for idx, fake := range fakes {
		if fake.callCount() != 3 {
			t.Fatalf("provider %d calls = %d, want 3", idx, fake.callCount())
		}
	}
}

func TestContextHook_DeterministicMergeOrder(t *testing.T) {
	providerA := &fakeContextProvider{
		handler: func(_ context.Context, op knowledge.ContextOp) (*knowledge.ContextResult, error) {
			return &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: op.Subject + "/a"}}}, nil
		},
	}
	providerB := &fakeContextProvider{
		handler: func(_ context.Context, op knowledge.ContextOp) (*knowledge.ContextResult, error) {
			return &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: op.Subject + "/b"}}}, nil
		},
	}
	hook, err := NewContextHook([]ContextProvider{
		{Name: "a", Provider: providerA},
		{Name: "b", Provider: providerB},
	})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}
	quest := &Quest{}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{
		{Subject: "req0"},
		{Subject: "req1"},
	}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	got := make([]string, 0, len(quest.Context.Knowledge))
	for _, item := range quest.Context.Knowledge {
		got = append(got, item.ID)
	}
	want := []string{"req0/a", "req0/b", "req1/a", "req1/b"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("knowledge order = %+v, want %+v", got, want)
	}
}

func TestContextHook_DedupAcrossRequests(t *testing.T) {
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "shared"}}},
	}
	hook, err := NewContextHook([]ContextProvider{{Name: "shared-provider", Provider: provider}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}
	quest := &Quest{}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{
		{Subject: "subject-0"},
		{Subject: "subject-1"},
	}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 1 {
		t.Fatalf("knowledge count = %d, want 1: %+v", len(quest.Context.Knowledge), quest.Context.Knowledge)
	}
	if provider.callCount() != 2 {
		t.Fatalf("provider calls = %d, want 2", provider.callCount())
	}
}

func BenchmarkContextHook_ConcurrentRequests(b *testing.B) {
	providers := make([]ContextProvider, 0, 3)
	for _, name := range []string{"a", "b", "c"} {
		providers = append(providers, ContextProvider{
			Name: name,
			Provider: &fakeContextProvider{
				result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: name}}},
				sleep:  10 * time.Millisecond,
			},
		})
	}
	hook, err := NewContextHook(providers)
	if err != nil {
		b.Fatalf("NewContextHook: %v", err)
	}
	requests := []ContextRequest{
		{Subject: "subject-0"},
		{Subject: "subject-1"},
		{Subject: "subject-2"},
	}
	quest := &Quest{}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		quest.Context.Knowledge = quest.Context.Knowledge[:0]
		// Three requests by three providers should complete in roughly one
		// provider sleep, about 3x faster than the prior request-sequential shape.
		if err := hook.Enrich(ctx, quest, requests); err != nil {
			b.Fatalf("Enrich: %v", err)
		}
	}
}

func TestContextHook_PackageNeutrality(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	packageForbidden := []string{
		"Task" + "Context",
		"Release" + "Context",
		"Project" + "Context",
		"Design" + "Context",
		"Dependency" + "Info",
		"Journey" + "Context",
		"Epic" + "Context",
		"Decision" + "Context",
	}
	hookForbidden := append([]string{}, packageForbidden...)
	hookForbidden = append(hookForbidden,
		"task"+"ID",
		"release"+"ID",
		"project"+"ID",
		"design"+"ID",
		"journey"+"ID",
		"epic"+"ID",
		"decision"+"ID",
	)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		src, err := os.ReadFile(entry.Name())
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", entry.Name(), err)
		}
		for _, term := range packageForbidden {
			if strings.Contains(string(src), term) {
				t.Fatalf("%s contains forbidden term %q", entry.Name(), term)
			}
		}
	}
	src, err := os.ReadFile("context_hook.go")
	if err != nil {
		t.Fatalf("ReadFile(context_hook.go): %v", err)
	}
	for _, term := range hookForbidden {
		if strings.Contains(string(src), term) {
			t.Fatalf("context_hook.go contains forbidden term %q", term)
		}
	}
}

func TestHookedHydrator_RunsInnerThenHook(t *testing.T) {
	inner := &hookStaticHydrator{quest: &Quest{
		Task: TaskIdentity{ID: "t1"},
	}}
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "k1"}}},
	}
	hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}
	hydrator := NewHookedHydrator(inner, hook, func(*Quest) []ContextRequest {
		return []ContextRequest{{Subject: "subject-1"}}
	})

	quest, err := hydrator.Hydrate(context.Background(), map[string]any{})
	if err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if quest.Task.ID != "t1" {
		t.Fatalf("Task.ID = %q, want t1", quest.Task.ID)
	}
	if len(quest.Context.Knowledge) != 1 || quest.Context.Knowledge[0].ID != "k1" {
		t.Fatalf("knowledge = %+v, want k1", quest.Context.Knowledge)
	}
}

func TestHookedHydrator_BuilderReceivesInnerOutput(t *testing.T) {
	inner := &hookStaticHydrator{quest: &Quest{
		Task: TaskIdentity{ID: "t1"},
	}}
	provider := &fakeContextProvider{
		result: &knowledge.ContextResult{Items: []knowledge.ContextItem{{ID: "k1"}}},
	}
	hook, err := NewContextHook([]ContextProvider{{Name: "alpha", Provider: provider}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}
	var capturedID string
	hydrator := NewHookedHydrator(inner, hook, func(quest *Quest) []ContextRequest {
		capturedID = quest.Task.ID
		return []ContextRequest{{Subject: quest.Task.ID}}
	})

	if _, err := hydrator.Hydrate(context.Background(), map[string]any{}); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	if capturedID != "t1" {
		t.Fatalf("builder saw Task.ID = %q, want t1", capturedID)
	}
	ops := provider.capturedOps()
	if len(ops) != 1 || ops[0].Subject != "t1" {
		t.Fatalf("provider ops = %+v, want subject t1", ops)
	}
}
