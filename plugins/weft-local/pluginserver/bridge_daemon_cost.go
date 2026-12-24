package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// The cost-summary protocol wire contract (costs_summary + params/result
// structs) is shared in internal/daemon/daemonproto. The plugin owns the SQL
// that joins cost_records to SDLC tables; the host CLI only routes and renders
// neutral summaries.
type costBackend struct {
	aggregate *sqlite.CostAggregator
}

func newCostBackend(p *weftlocal.Plugin) (*costBackend, error) {
	return buildCostBackend(p.DaemonCapabilities().NewCostAggregator)
}

func newCostBackendContext(ctx context.Context, p *weftlocal.Plugin) (*costBackend, error) {
	return buildCostBackend(func() (*sqlite.CostAggregator, error) {
		return p.DaemonCapabilities().NewCostAggregatorContext(ctx)
	})
}

func buildCostBackend(open func() (*sqlite.CostAggregator, error)) (*costBackend, error) {
	aggregate, err := open()
	if err != nil {
		return nil, fmt.Errorf("daemon cost backend: %w", err)
	}
	return &costBackend{
		aggregate: aggregate,
	}, nil
}

// lazyCostBackend defers construction of the real costBackend (which resolves
// the plugin's SQLite store via the DaemonCapabilities cost-aggregator factory)
// until the FIRST costs_summary request. RegisterDaemonCostHandlers used to
// build the backend eagerly at registration, which forced the store open during
// the stdio handshake — fatal when the local .weft/sdlc.db is
// foreign/incompatible, and pointless in a quest-only (or cloud) boot where
// weft-local is not the storage backend and no costs_summary request ever
// arrives. This mirrors lazyDaemonWorkerBackend so the whole daemon bridge set
// honors the lazyStore invariant: NO boot-time store open in any mode; open on
// first real use.
//
// The build result is latched ONLY on success. On failure nothing is latched:
// the inner lazyStore owns fatal-vs-transient classification (it latches and
// re-returns a fatal IncompatibleDatabaseError cheaply, and lets a transient
// failure be retried), so this layer re-invoking build() after a failure costs
// nothing when the failure is fatal and enables recovery when it is transient.
// A sync.Once here would re-latch the inner transient failure for the process
// lifetime — the same defect, one layer up.
//
// The success latch is deliberate: delegating every resolve through the inner
// LazyHandle would cache the opened store but reconstruct the cost backend
// around it on each request. Pinned by
// TestLazyCostBackend_LatchesSuccessAndDoesNotRebuild (success reuse),
// TestLazyCostBackend_RetriesTransientError (transient retry),
// TestLazyCostBackend_DoesNotLatchFailure (fatal not re-latched here), and
// TestLazyCostBackend_CloseBeforeOpen (terminal closure).
type lazyCostBackend struct {
	plugin  *weftlocal.Plugin
	mu      sync.Mutex
	backend *costBackend

	// build constructs the real backend. Production sets it to newCostBackendContext
	// in RegisterDaemonCostHandlers; tests inject a fake to exercise
	// transient-vs-fatal classification without a filesystem. It is never nil
	// in production.
	build func(context.Context) (*costBackend, error)
}

// resolve builds the real backend on first successful use. A failed build is
// not latched; see the type doc comment.
func (l *lazyCostBackend) resolve() (*costBackend, error) {
	return l.resolveContext(context.Background())
}

func (l *lazyCostBackend) resolveContext(ctx context.Context) (*costBackend, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.backend != nil {
		return l.backend, nil
	}
	b, err := l.build(ctx)
	if err != nil {
		return nil, err
	}
	l.backend = b
	return b, nil
}

// handleCostsSummary resolves the backend on first use and delegates, mapping a
// store-open failure to a clear STORAGE_INIT_FAILED protocol error (the same
// contract the worker bridge uses) instead of a boot-time crash.
func (l *lazyCostBackend) handleCostsSummary(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	p, err := decodeCostsSummary(params)
	if err != nil {
		return nil, err
	}
	b, err := l.resolveContext(ctx)
	if errors.Is(err, storeinit.ErrCanonicalStoreAbsent) {
		return hostproto.MarshalResult(hostproto.CostsSummaryResult{GroupBy: p.GroupBy, Total: &hostproto.CostTotalSummary{}}, "cost")
	}
	if err != nil {
		return nil, workerProtocolError("STORAGE_INIT_FAILED", fmt.Sprintf("failed to initialize local storage: %v", err))
	}
	return b.summarize(ctx, p)
}

// RegisterDaemonCostHandlers wires costs_summary onto the "daemon" component.
// It reuses the plugin's SQLite store via the plugin-owned DaemonCapabilities
// cost-aggregator factory (no raw *sql.DB crosses the plugin boundary).
//
// The backend (and thus the SQLite store) is opened lazily on the first
// costs_summary request, not at registration: a foreign/incompatible local DB
// or a quest-only boot that never receives cost traffic must not open/migrate
// the store or crash the stdio handshake. A first-request open failure surfaces
// as a clear STORAGE_INIT_FAILED protocol error. Registration opens nothing and
// cannot fail, so it returns the registered components (["daemon"]) directly
// for InitResponse merge via MergeComponents.
func RegisterDaemonCostHandlers(r *Registry, p *weftlocal.Plugin) []string {
	l := &lazyCostBackend{plugin: p}
	l.build = func(ctx context.Context) (*costBackend, error) { return newCostBackendContext(ctx, l.plugin) }
	r.Register(hostproto.ComponentDaemon, hostproto.MethodCostsSummary, l.handleCostsSummary)
	return []string{hostproto.ComponentDaemon}
}

func decodeCostsSummary(params json.RawMessage) (hostproto.CostsSummaryParams, error) {
	var p hostproto.CostsSummaryParams
	if err := hostproto.DecodeParams(params, &p, "cost"); err != nil {
		return p, err
	}
	switch p.GroupBy {
	case "":
		p.GroupBy = "executor"
	case "executor", "release", "project":
	default:
		return p, daemonproto.Error(daemonproto.CodeInvalidParams, fmt.Sprintf("invalid group_by value: %q (must be executor, release, or project)", p.GroupBy))
	}
	return p, nil
}

func (b *costBackend) summarize(ctx context.Context, p hostproto.CostsSummaryParams) (json.RawMessage, error) {
	groupBy := p.GroupBy
	since := time.Unix(0, p.SinceUnixNanos).UTC()

	result := hostproto.CostsSummaryResult{GroupBy: groupBy}
	switch groupBy {
	case "executor":
		rows, err := b.aggregate.AggregateByExecutor(ctx, since)
		if err != nil {
			return nil, daemonproto.Error(hostproto.CodeInternal, err.Error())
		}
		result.Executors = mapCostExecutors(rows)
	case "release", "project":
		rows, err := b.aggregate.AggregateByGroup(ctx, groupBy, p.GroupID, since)
		if err != nil {
			return nil, daemonproto.Error(hostproto.CodeInternal, err.Error())
		}
		result.Groups = mapCostGroups(rows)
	}

	total, err := b.aggregate.AggregateTotal(ctx, since)
	if err != nil {
		return nil, daemonproto.Error(hostproto.CodeInternal, err.Error())
	}
	result.Total = mapCostTotal(total)

	return hostproto.MarshalResult(result, "cost")
}

func mapCostExecutors(rows []sqlite.CostExecutorSummary) []hostproto.CostExecutorSummary {
	out := make([]hostproto.CostExecutorSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, hostproto.CostExecutorSummary{
			ExecutorName:  row.ExecutorName,
			InputTokens:   row.InputTokens,
			OutputTokens:  row.OutputTokens,
			TotalAmount:   row.TotalAmount,
			SessionCount:  row.SessionCount,
			AverageAmount: row.AverageAmount,
		})
	}
	return out
}

func mapCostGroups(rows []sqlite.CostGroupSummary) []hostproto.CostGroupSummary {
	out := make([]hostproto.CostGroupSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, hostproto.CostGroupSummary{
			GroupKind:     row.GroupKind,
			GroupID:       row.GroupID,
			GroupLabel:    row.GroupLabel,
			InputTokens:   row.InputTokens,
			OutputTokens:  row.OutputTokens,
			TotalAmount:   row.TotalAmount,
			SessionCount:  row.SessionCount,
			AverageAmount: row.AverageAmount,
		})
	}
	return out
}

func mapCostTotal(row *sqlite.CostTotalSummary) *hostproto.CostTotalSummary {
	if row == nil {
		return nil
	}
	return &hostproto.CostTotalSummary{
		InputTokens:   row.InputTokens,
		OutputTokens:  row.OutputTokens,
		TotalAmount:   row.TotalAmount,
		SessionCount:  row.SessionCount,
		AverageAmount: row.AverageAmount,
	}
}
