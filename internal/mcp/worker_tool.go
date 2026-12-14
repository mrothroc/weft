package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/consumerliveness"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/logtail"
	"wefthq.dev/weft/internal/worker/roster"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

const workerEscalationsAction = "escalations"

// WorkerTool observes worker processes, project execution capacity, and queue-consumer pulses.
type WorkerTool struct {
	// entries is the runtime-registry read seam for `list`. Defaults to opening
	// the real per-user runtime registry; overridable in tests for hermetic
	// roster assertions. Production never sees a nil here (NewWorkerTool sets it).
	entries func() ([]runtimeregistry.Entry, error)
	// newTailer builds the log tailer used by `logs`. Overridable so tests can
	// point at a temp runtime-registry dir; production uses logtail.NewWithInputs
	// (~/.weft/runtime/workers).
	newTailer func() (*logtail.Tailer, error)
	// runtimeInputs is the invocation-captured runtime pool. It is threaded from
	// the composition root through DaemonToolDeps so neither the roster nor the
	// log tailer reads WEFT_RUNTIME_DIR ambiently.
	runtimeInputs runtimepath.Inputs

	liveness           *consumerliveness.Reader
	workerLister       WorkerLister
	registry           *executor.ExecutorRegistry
	escalationProvider escalation.EscalationProvider
	pendingEscalations *escalation.PendingReader
	provenanceReporter provenance.ProvenanceReporter
	projectRoot        string
	validateBindings   func(string) error
}

// NewWorkerTool creates a WorkerTool backed by the default per-user runtime
// registry (the same registry `weft worker list` reads) and the default log
// tailer. It is the zero-input constructor for non-composition callers; the
// composition root supplies captured inputs through NewWorkerToolWithDeps.
func NewWorkerTool() *WorkerTool {
	return newWorkerTool(runtimepath.Inputs{})
}

func newWorkerTool(inputs runtimepath.Inputs) *WorkerTool {
	return &WorkerTool{
		entries:       func() ([]runtimeregistry.Entry, error) { return defaultRuntimeRegistryEntries(inputs) },
		newTailer:     func() (*logtail.Tailer, error) { return logtail.NewWithInputs(inputs) },
		runtimeInputs: inputs,
		liveness:      &consumerliveness.Reader{},
	}
}

// NewWorkerToolWithDeps gives the observation views the app's pinned collaborators.
func NewWorkerToolWithDeps(registry *executor.ExecutorRegistry, deps DaemonToolDeps, liveness *consumerliveness.Reader) *WorkerTool {
	t := newWorkerTool(deps.RuntimeInputs)
	if liveness != nil {
		t.liveness = liveness
	}
	t.workerLister = deps.WorkerLister
	t.registry = registry
	t.escalationProvider = deps.EscalationProvider
	t.pendingEscalations = deps.PendingEscalationReader()
	t.provenanceReporter = deps.ProvenanceReporter
	t.projectRoot = deps.ProjectRoot
	t.validateBindings = deps.ValidateBindings
	return t
}

// newWorkerToolRuntimeRegistry opens the invocation-captured runtime registry
// for the worker tool's roster read. Overridable so tests can observe the exact
// registry the tool builds without touching the real ~/.weft.
var newWorkerToolRuntimeRegistry = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
	return runtimeregistry.NewWithInputs(inputs)
}

// defaultRuntimeRegistryEntries opens the invocation-captured runtime registry
// and returns its recorded entries.
func defaultRuntimeRegistryEntries(inputs runtimepath.Inputs) ([]runtimeregistry.Entry, error) {
	reg, err := newWorkerToolRuntimeRegistry(inputs)
	if err != nil {
		return nil, fmt.Errorf("open worker runtime registry: %w", err)
	}
	entries, err := reg.List()
	if err != nil {
		return nil, fmt.Errorf("list worker runtime entries: %w", err)
	}
	return entries, nil
}

// Definition returns the MCP tool schema for the worker tool. The action enum is
// observe-only; it names no lifecycle verb.
func (t *WorkerTool) Definition() gomcp.Tool {
	return gomcp.NewTool("worker",
		gomcp.WithDescription("Observe workers and execution capacity. Use `action=list` for the local process roster, `action=list view=execution` for worker rows and configured executors, or `action=list view=registry` for this process's executor capacity and work-session provenance. Use `action=liveness` for the current project's queue-consumer pulse (live, stale, absent, or unavailable). Use `action=escalations` for the current project's pending worker decisions. Use `action=logs worker_id=<id>` to read captured worker logs. Logs require identity-bound generation evidence. Use allow_legacy to read older logs with warnings. Start and stop workers through the terminal."),
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Description("Observe operation to perform (observe-only; no lifecycle)."),
			gomcp.Enum("list", "logs", "liveness", workerEscalationsAction),
		),
		gomcp.WithString("view",
			gomcp.Description("List view. Roster shows local process identities, execution shows worker inventory and configured executors, registry shows in-process executor capacity."),
			gomcp.Enum("roster", "execution", "registry"), gomcp.DefaultString("roster"),
		),
		gomcp.WithString("worker_id",
			gomcp.Description("Optional worker filter for the roster view. Required for logs."),
		),
		gomcp.WithBoolean("allow_legacy", gomcp.Description("Read unmarked logs using current secrets; warnings accompany the result and existing files remain unchanged.")),
		gomcp.WithString("source", gomcp.Description("Filter fixed capture source; unknown selects unlabelled legacy lines.")),
		gomcp.WithNumber("lines",
			gomcp.Description(fmt.Sprintf("Number of trailing log lines to return for the logs action (default %d). Bounds the log tail and the crash-dump section independently.", logtail.DefaultTailLines)),
		),
	)
}

// Handle routes a CallToolRequest to the appropriate observe handler.
func (t *WorkerTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	action, _ := req.Params.Arguments["action"].(string)

	// Gate check retained for parity with other tools (currently a no-op).
	if err := CheckGate(fmt.Sprintf("worker.%s", action)); err != nil {
		return SanitizeError("worker", err)
	}

	switch action {
	case "list":
		return t.handleListView(ctx, req.Params.Arguments)
	case "liveness":
		report, err := t.liveness.Read(ctx)
		if err != nil {
			return gomcp.NewToolResultError(err.Error()), nil
		}
		return JsonResult(report)
	case workerEscalationsAction:
		report, err := t.pendingEscalations.Read(ctx)
		if result := inboxBusyResult(err); result != nil {
			return result, nil
		}
		if errors.Is(err, escalation.ErrPendingReaderUnavailable) {
			return protocolErrorResult("FAILED_PRECONDITION", err.Error(), nil), nil
		}
		if err != nil {
			return gomcp.NewToolResultError(err.Error()), nil
		}
		return JsonResult(report)
	case "logs":
		return t.handleLogs(ctx, req)
	default:
		return gomcp.NewToolResultError(fmt.Sprintf("unknown action: %q", action)), nil
	}
}

func (t *WorkerTool) handleListView(ctx context.Context, args map[string]any) (*gomcp.CallToolResult, error) {
	rawView, hasView := args["view"]
	view, _ := rawView.(string)
	if !hasView || view == "roster" {
		return t.handleList(ctx, StringArg(args, "worker_id"))
	}
	if view != "execution" && view != "registry" {
		return protocolErrorResult("INVALID_PARAMS", "worker list view must be roster, execution, or registry", nil), nil
	}
	// These views cannot filter by worker. An empty worker_id applies no
	// filter, as on the roster view; any other value is refused.
	if raw, hasWorker := args["worker_id"]; hasWorker {
		if id, isString := raw.(string); !isString || id != "" {
			return protocolErrorResult("INVALID_PARAMS", "worker_id is only supported by the roster view", nil), nil
		}
	}
	if t.validateBindings != nil {
		if err := t.validateBindings("worker list " + view); err != nil {
			return gomcp.NewToolResultError(err.Error()), nil
		}
	}
	if view == "execution" {
		return t.handleExecutionList(ctx)
	}
	return t.handleRegistryList(ctx)
}

// handleList enumerates the runtime registry and returns the identity-verified
// roster. Rows carry worker_id/location/mode/state/shape — identical semantics
// to the CLI roster. When workerID is non-empty the roster is restricted to that
// single worker (observe one worker); an unknown id yields an empty roster.
func (t *WorkerTool) handleList(_ context.Context, workerID string) (*gomcp.CallToolResult, error) {
	if t == nil || t.entries == nil {
		return gomcp.NewToolResultError("worker listing unavailable: no runtime registry configured"), nil
	}
	entries, err := t.entries()
	if err != nil {
		return SanitizeError("worker.list", err)
	}
	rows := roster.Build(entries)
	if workerID != "" {
		filtered := rows[:0:0]
		for _, r := range rows {
			if r.WorkerID == workerID {
				filtered = append(filtered, r)
			}
		}
		rows = filtered
	}
	return JsonResult(map[string]any{
		"workers": rows,
		"count":   len(rows),
	})
}

// handleLogs returns the tail of a headless worker's log sink, followed by its
// crash-dump section when there is one. It reuses the same internal/worker/logtail
// seam the CLI `weft worker logs` uses, so tailing is not reimplemented here and
// the ordinary bytes are already redacted at capture time; the crash section is
// sanitized by the external collector before persistence.
func (t *WorkerTool) handleLogs(_ context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if t == nil {
		return gomcp.NewToolResultError(logsink.SafeReadError(fmt.Errorf("worker logs unavailable: no runtime registry configured")).Error()), nil
	}
	workerID, _ := req.Params.Arguments["worker_id"].(string)
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return gomcp.NewToolResultError(logsink.SafeReadError(fmt.Errorf("invalid: worker_id is required for logs action")).Error()), nil
	}

	lines := logtail.DefaultTailLines
	if v, ok := req.Params.Arguments["lines"].(float64); ok && int(v) > 0 {
		lines = int(v)
	}

	newTailer := t.newTailer
	if newTailer == nil {
		newTailer = func() (*logtail.Tailer, error) { return logtail.NewWithInputs(t.runtimeInputs) }
	}
	tailer, err := newTailer()
	if err != nil {
		return gomcp.NewToolResultError(logsink.SafeReadError(fmt.Errorf("failed to open worker log registry: %s", logsink.ReadDisplayValue(err.Error()))).Error()), nil
	}

	allowLegacy, _ := req.Params.Arguments["allow_legacy"].(bool)
	source, _ := req.Params.Arguments["source"].(string)
	result, err := tailer.Read(workerID, lines, logsink.ReadOptions{AllowLegacy: allowLegacy, Source: source})
	if err != nil {
		if os.IsNotExist(err) {
			return gomcp.NewToolResultError(logsink.SafeReadError(fmt.Errorf("no log for worker %q in runtime root %q; is it a headless worker started with `weft worker start -d`?", logsink.ReadDisplayValue(workerID), logsink.ReadDisplayValue(tailer.RuntimeRoot()))).Error()), nil
		}
		return gomcp.NewToolResultError(logsink.SafeReadError(err).Error()), nil
	}

	response, encodeErr := JsonResult(map[string]any{
		"worker_id": logsink.ReadDisplayValue(workerID),
		"lines":     lines,
		"log":       string(result.Data),
		"legacy":    result.Legacy,
		"warnings":  result.Warnings,
	})
	if encodeErr != nil {
		return nil, encodeErr
	}
	matcher, admissionErr := redaction.Environment(os.Environ())
	if admissionErr != nil {
		return gomcp.NewToolResultError(admissionErr.Error()), nil
	}
	// Validate the exact serialized envelope, including numeric metadata and JSON
	// escaping. Refuse rather than replacing numeric tokens with invalid JSON.
	for _, content := range response.Content {
		if text, ok := content.(gomcp.TextContent); ok {
			if err := redaction.ValidateGenerated(matcher, text.Text); err != nil {
				return gomcp.NewToolResultError(err.Error()), nil
			}
		}
	}
	return response, nil
}

var _ Tool = (*WorkerTool)(nil)
