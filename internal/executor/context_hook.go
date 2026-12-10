package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"wefthq.dev/weft/core/knowledge"
)

const providerAttributionMetaKey = "__provider"

// ContextRequest is the neutral hydration request the executor passes to
// context providers. All domain-shaped data lives in Metadata; no provider
// vocabulary appears as typed fields.
type ContextRequest struct {
	Source   string         // provider name; empty = fan-out to all
	Subject  string         // entity id being enriched (provider-defined)
	Relation string         // requested relation class (provider-defined)
	Topic    string         // free-text query hint
	Kind     string         // provider-defined kind narrow
	Evidence []string       // opaque caller-supplied evidence tokens
	Metadata map[string]any // provider-specific request hints
}

// ContextProvider binds a neutral knowledge.ContextReader to a name + timeout.
type ContextProvider struct {
	// Name must be unique across all providers in a ContextHook;
	// NewContextHook returns an error otherwise. Name must not be empty.
	Name     string
	Provider knowledge.ContextReader
	Timeout  time.Duration // 0 = use hook default
}

// ContextHook is the executor-side context-hydration composition point. It
// fans out neutral ContextRequests to a set of ContextProviders, collects
// their ContextResults, and appends surviving items to the quest. Errors,
// timeouts, and malformed items are degraded with a WARN log; Enrich never
// aborts hydration.
type ContextHook struct {
	providers      []ContextProvider
	defaultTimeout time.Duration
	logger         *slog.Logger
}

type ContextHookOption func(*ContextHook)

func WithDefaultTimeout(d time.Duration) ContextHookOption {
	return func(h *ContextHook) { h.defaultTimeout = d }
}

func WithLogger(l *slog.Logger) ContextHookOption {
	return func(h *ContextHook) { h.logger = l }
}

func NewContextHook(providers []ContextProvider, opts ...ContextHookOption) (*ContextHook, error) {
	if err := validateContextProviders(providers); err != nil {
		return nil, err
	}
	h := &ContextHook{
		providers:      append([]ContextProvider(nil), providers...),
		defaultTimeout: 5 * time.Second,
		logger:         slog.Default(),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h, nil
}

// Enrich fans out the provided requests to matching providers and appends
// returned knowledge in deterministic request order, then provider order.
func (h *ContextHook) Enrich(ctx context.Context, quest *Quest, requests []ContextRequest) error {
	if h == nil || quest == nil || len(h.providers) == 0 || len(requests) == 0 {
		return nil
	}
	type providerJob struct {
		reqIdx      int
		providerIdx int
		req         ContextRequest
		provider    ContextProvider
	}
	jobs := make([]providerJob, 0, len(requests)*len(h.providers))
	for reqIdx, req := range requests {
		targets := h.resolveTargets(req)
		for _, target := range targets {
			jobs = append(jobs, providerJob{
				reqIdx:      reqIdx,
				providerIdx: target.providerIdx,
				req:         req,
				provider:    target.provider,
			})
		}
	}
	if len(jobs) == 0 {
		return nil
	}

	results := make([]indexedProviderResult, len(jobs))
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for idx, job := range jobs {
		idx, job := idx, job
		wg.Add(1)
		go func() {
			defer wg.Done()
			result := h.callOneProvider(ctx, job.req, job.provider)
			mu.Lock()
			results[idx] = indexedProviderResult{
				reqIdx:       job.reqIdx,
				providerIdx:  job.providerIdx,
				providerName: job.provider.Name,
				result:       result,
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	seen := make(map[string]bool)
	for _, r := range results {
		if r.result == nil {
			continue
		}
		for _, item := range r.result.Items {
			if item.ID == "" {
				h.logger.Warn("context hook: malformed item dropped", "provider", r.providerName, "reason", "empty id")
				continue
			}
			key := r.providerName + "\x00" + item.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			// Clone the provider-returned metadata before stamping the
			// attribution key. Providers may cache or share ContextItem
			// values across calls; mutating the original map in place
			// would leak the executor's attribution key back into the
			// provider's internal state.
			cloned := make(map[string]any, len(item.Metadata)+1)
			for k, v := range item.Metadata {
				cloned[k] = v
			}
			cloned[providerAttributionMetaKey] = r.providerName
			item.Metadata = cloned
			quest.Context.Knowledge = append(quest.Context.Knowledge, item)
		}
	}
	return nil
}

func validateContextProviders(providers []ContextProvider) error {
	seen := make(map[string]int, len(providers))
	for idx, provider := range providers {
		if provider.Name == "" {
			return fmt.Errorf("context hook: provider name must be non-empty at index %d", idx)
		}
		if firstIdx, ok := seen[provider.Name]; ok {
			return fmt.Errorf("context hook: duplicate provider name %q at indexes %d and %d", provider.Name, firstIdx, idx)
		}
		seen[provider.Name] = idx
	}
	return nil
}

type providerTarget struct {
	providerIdx int
	provider    ContextProvider
}

func (h *ContextHook) resolveTargets(req ContextRequest) []providerTarget {
	if req.Source == "" {
		targets := make([]providerTarget, 0, len(h.providers))
		for idx, provider := range h.providers {
			targets = append(targets, providerTarget{providerIdx: idx, provider: provider})
		}
		return targets
	}
	for idx, p := range h.providers {
		if p.Name == req.Source {
			return []providerTarget{{providerIdx: idx, provider: p}}
		}
	}
	return nil
}

type indexedProviderResult struct {
	reqIdx       int
	providerIdx  int
	providerName string
	result       *knowledge.ContextResult
}

func (h *ContextHook) callOneProvider(ctx context.Context, req ContextRequest, p ContextProvider) *knowledge.ContextResult {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = h.defaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	op := knowledge.ContextOp{
		Topic:    req.Topic,
		Subject:  req.Subject,
		Kind:     req.Kind,
		Metadata: mergeRequestMetadata(req),
	}
	res, err := p.Provider.Context(cctx, op)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(cctx.Err(), context.DeadlineExceeded) {
			h.logger.Warn("context hook: provider timeout", "provider", p.Name, "subject", req.Subject)
		} else if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			h.logger.Debug("context hook: provider canceled", "provider", p.Name, "subject", req.Subject)
		} else {
			h.logger.Warn("context hook: provider error", "provider", p.Name, "subject", req.Subject, "err", err)
		}
		return nil
	}
	return res
}

func mergeRequestMetadata(req ContextRequest) map[string]any {
	out := make(map[string]any, len(req.Metadata)+2)
	for k, v := range req.Metadata {
		out[k] = v
	}
	if req.Relation != "" {
		out["relation"] = req.Relation
	}
	if len(req.Evidence) > 0 {
		out["evidence"] = append([]string(nil), req.Evidence...)
	}
	return out
}

// HookedHydrator wraps an inner Hydrator with a ContextHook so callers can
// compose hydration + provider-supplied context enrichment in one step. The
// RequestBuilder closure receives the post-inner-population quest and returns
// the requests the hook should fan out.
type HookedHydrator struct {
	Inner          Hydrator
	Hook           *ContextHook
	RequestBuilder func(*Quest) []ContextRequest
}

func NewHookedHydrator(inner Hydrator, hook *ContextHook, builder func(*Quest) []ContextRequest) *HookedHydrator {
	return &HookedHydrator{Inner: inner, Hook: hook, RequestBuilder: builder}
}

func (h *HookedHydrator) Hydrate(ctx context.Context, contextMap map[string]any) (*Quest, error) {
	quest, err := h.Inner.Hydrate(ctx, contextMap)
	if err != nil {
		return nil, err
	}
	if h.Hook == nil || h.RequestBuilder == nil {
		return quest, nil
	}
	if err := h.Hook.Enrich(ctx, quest, h.RequestBuilder(quest)); err != nil {
		return quest, err
	}
	return quest, nil
}

var _ Hydrator = (*HookedHydrator)(nil)
