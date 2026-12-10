package integrationtest

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	receiptadapter "wefthq.dev/weft/internal/testutil/receiptprovider/adapter"
)

// Keep policy, session and queue observations while all receipt state is owned
// by the same shared provider double used by dispatch/MCP tests.
func newReceiptFixtureTool(t *testing.T, reg *executor.ExecutorRegistry, deps mcp.DaemonToolDeps) *mcp.DaemonTool {
	t.Helper()
	if deps.ProjectRoot == "" {
		deps.ProjectRoot = t.TempDir()
	}
	var lifecycle dispatch.DispatchLifecycle
	if deps.DispatchDeps != nil {
		lifecycle = deps.DispatchDeps.Lifecycle
	}
	original := deps.Enqueuer
	wrap := func(q mcp.TaskEnqueuer) mcp.TaskEnqueuer {
		if q == nil {
			return nil
		}
		if _, ok := q.(dispatch.GuardedProvider); ok {
			return q
		}
		return receiptadapter.NewAdapter(q.SubmitTask, deps.WorkSessionBeginner, lifecycle)
	}
	deps.Enqueuer = wrap(original)
	if original != nil && deps.LocalEnqueuer == original {
		deps.LocalEnqueuer = deps.Enqueuer
	} else {
		deps.LocalEnqueuer = wrap(deps.LocalEnqueuer)
	}
	if deps.EscalationProvider != nil {
		if _, ok := deps.EscalationProvider.(escalation.AtomicResolver); !ok {
			deps.EscalationProvider = &receiptprovider.Escalations{Source: deps.EscalationProvider, Path: filepath.Join(deps.ProjectRoot, ".weft", "daemon.db")}
		}
	}
	return mcp.NewDaemonToolWithDeps(reg, deps)
}
func receiptLocalQueue(t *testing.T, reg *executor.ExecutorRegistry, q *enqueueTestLocalQueue, deps mcp.DaemonToolDeps) mcp.TaskEnqueuer {
	t.Helper()
	var lifecycle dispatch.DispatchLifecycle
	if deps.DispatchDeps != nil {
		lifecycle = deps.DispatchDeps.Lifecycle
	}
	adapter := receiptadapter.NewAdapter(func(ctx context.Context, r dispatch.EnqueueRequest) error {
		spec, err := dispatch.LocalQueueSpecFromRequest(r)
		if err != nil {
			return err
		}
		return q.Enqueue(ctx, spec)
	}, deps.WorkSessionBeginner, lifecycle)
	return mcp.NewLocalEnqueuer(reg, adapter)
}

func receiptEscalationStore(t *testing.T, root string) (*escalation.Store, error) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		return nil, err
	}
	return escalation.NewStore(filepath.Join(root, ".weft", "daemon.db"))
}
