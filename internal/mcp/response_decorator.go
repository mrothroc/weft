package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/plugin"
)

type escalationHintCounter interface {
	CountPendingEscalations(ctx context.Context) (int, error)
}

type escalationCounterProvider interface {
	EscalationHintCounter() escalationHintCounter
}

// workerLaneSnapshotter sources a neutral execution-lane snapshot. The host
// owns the live worker-listing path; this seam lets the host push the snapshot
// into plugin tool requests without the plugin reaching back across the
// host/plugin boundary (the transport is strictly host->plugin).
type workerLaneSnapshotter interface {
	Snapshot(ctx context.Context) WorkerLaneSnapshot
}

type workerLaneSnapshotProvider interface {
	WorkerLaneSnapshotter() workerLaneSnapshotter
}

// workerLanesArgKey is the neutral, host-injected argument key carrying the
// execution-lane snapshot from host to plugin inside a tool request's
// arguments. The underscore prefix marks it as a host transport detail (not a
// user/SDLC argument); plugins can declare which actions accept it. It names no SDLC
// concept — SDLC-conditional rendering of the snapshot happens plugin-side.
const workerLanesArgKey = "_worker_lanes"

// workerLaneAwareTools is the set of (neutral) tool names whose responses can
// carry a worker-availability hint. Tool names are neutral identifiers; the
// SDLC decision of whether/how to render the snapshot lives plugin-side.
var workerLaneAwareTools = map[string]struct{}{
	"tasks":    {},
	"releases": {},
}

// wrapToolHandlerWithWorkerLanes injects a neutral execution-lane snapshot into
// the request arguments of worker-lane-aware tools before the handler runs, so
// the plugin can render an SDLC-aware availability hint from host-owned worker
// data. Plugin schemas must opt in for each action. The wrapper forwards the
// request unchanged for other tools, missing snapshotters, and empty snapshots.
func wrapToolHandlerWithWorkerLanes(tool Tool, next func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error), snapshotter workerLaneSnapshotter) func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if snapshotter == nil {
		return next
	}
	if _, ok := workerLaneAwareTools[tool.Definition().Name]; !ok {
		return next
	}
	return func(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		if policy, ok := tool.(injectedArgumentPolicy); ok {
			action, _ := req.Params.Arguments["action"].(string)
			if !policy.AcceptsInjectedArgument(action, workerLanesArgKey) {
				return next(ctx, req)
			}
		}
		snap := snapshotter.Snapshot(ctx)
		if snap.BindingError != "" {
			return gomcp.NewToolResultError(snap.BindingError), nil
		}
		if snap.Empty() {
			return next(ctx, req)
		}
		req.Params.Arguments = injectWorkerLanes(req.Params.Arguments, snap)
		return next(ctx, req)
	}
}

// injectWorkerLanes returns an arguments map with the neutral worker-lane
// snapshot set under workerLanesArgKey. The input map is not mutated (a fresh
// map is returned) so concurrent reuse of the request arguments is safe.
func injectWorkerLanes(args map[string]any, snap WorkerLaneSnapshot) map[string]any {
	out := make(map[string]any, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	lanes := map[string]any{}
	if len(snap.LocalEngines) > 0 {
		lanes["local_engines"] = snap.LocalEngines
	}
	if snap.RemoteOnline > 0 {
		lanes["remote_online"] = snap.RemoteOnline
	}
	if snap.CloudDispatch {
		lanes["cloud_dispatch"] = true
	}
	out[workerLanesArgKey] = lanes
	return out
}

func detectWorkerLaneSnapshotter(tools []Tool) workerLaneSnapshotter {
	for _, tool := range tools {
		provider, ok := tool.(workerLaneSnapshotProvider)
		if !ok {
			continue
		}
		if s := provider.WorkerLaneSnapshotter(); s != nil {
			return s
		}
	}
	return nil
}

func wrapToolHandlerWithEscalationHint(tool Tool, next func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error), counter escalationHintCounter) func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	// Closed worker reports and static refusals bypass the hint count.
	toolName := tool.Definition().Name
	return func(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		result, err := next(ctx, req)
		if err != nil || result == nil || counter == nil {
			return result, err
		}

		action := StringArg(req.Params.Arguments, "action")
		if (toolName == "daemon" && daemonObservationRetirements[action] != "") ||
			(toolName == "worker" && (action == "liveness" || action == workerEscalationsAction)) {
			return result, err
		}

		count, countErr := counter.CountPendingEscalations(ctx)
		if countErr != nil {
			if plugin.IsDaemonRestartRequired(countErr) {
				return gomcp.NewToolResultError(countErr.Error()), nil
			}
			slog.Debug("failed to count pending escalations for MCP response hint",
				"tool", toolName,
				"error", countErr,
			)
			return result, err
		}
		if count <= 0 {
			return result, err
		}

		decorated, decorateErr := decorateResultWithPatternGuidance(result, escalationHintGuidance(count))
		if decorateErr != nil {
			slog.Debug("failed to decorate MCP response with escalation hint",
				"tool", tool.Definition().Name,
				"error", decorateErr,
			)
			return result, err
		}
		return decorated, err
	}
}

func detectEscalationHintCounter(tools []Tool) escalationHintCounter {
	for _, tool := range tools {
		provider, ok := tool.(escalationCounterProvider)
		if !ok {
			continue
		}
		if counter := provider.EscalationHintCounter(); counter != nil {
			return counter
		}
	}
	return nil
}

func escalationHintGuidance(count int) PatternGuidance {
	actions := []ActionStep{
		Step(ToolCmd("worker", workerEscalationsAction), "Review pending human decisions"),
	}
	return PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         fmt.Sprintf("ATTENTION: %d escalation(s) pending human decision. Run %s.", count, ToolCmd("worker", workerEscalationsAction)),
	}
}

func mergePatternGuidanceJSON(text string, hint PatternGuidance) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		payload := map[string]any{"pattern_guidance": hint}
		out, err := json.Marshal(payload)
		if err != nil {
			return "", fmt.Errorf("marshal empty guidance wrapper: %w", err)
		}
		return string(out), nil
	}

	var merged map[string]any
	if err := json.Unmarshal([]byte(text), &merged); err != nil || merged == nil {
		payload := map[string]any{
			"data":             text,
			"pattern_guidance": hint,
		}
		out, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return "", fmt.Errorf("marshal guided wrapper: %w", marshalErr)
		}
		return string(out), nil
	}

	existing := PatternGuidance{}
	if raw, ok := merged["pattern_guidance"]; ok {
		existingBytes, err := json.Marshal(raw)
		if err == nil {
			_ = json.Unmarshal(existingBytes, &existing)
		}
	}
	merged["pattern_guidance"] = appendPatternGuidance(existing, hint)

	out, err := json.Marshal(merged)
	if err != nil {
		return "", fmt.Errorf("marshal decorated response: %w", err)
	}
	return string(out), nil
}

func appendPatternGuidance(existing, hint PatternGuidance) PatternGuidance {
	if strings.TrimSpace(existing.Guidance) == "" && len(existing.RequiredActions) == 0 {
		return hint
	}

	existing.NextStepRequired = existing.NextStepRequired || hint.NextStepRequired
	if strings.TrimSpace(existing.Guidance) == "" {
		existing.Guidance = hint.Guidance
	} else if !strings.Contains(existing.Guidance, hint.Guidance) {
		existing.Guidance = strings.TrimSpace(existing.Guidance + "\n\n" + hint.Guidance)
	}

	// Append every action the hint carries (deduped by command), not just the
	// first — so the merge is correct for multi-action hints, not only the
	// single-action escalation case.
	for _, action := range hint.RequiredActions {
		if !hasRequiredAction(existing.RequiredActions, action.Command) {
			existing.RequiredActions = append(existing.RequiredActions, action)
		}
	}
	existing.StepNumber = 1
	existing.TotalSteps = len(existing.RequiredActions)
	return existing
}

func hasRequiredAction(actions []ActionStep, command string) bool {
	for _, action := range actions {
		if action.Command == command {
			return true
		}
	}
	return false
}

// decorateResultWithPatternGuidance merges arbitrary pattern_guidance into a
// CallToolResult's text content. Used by the escalation-hint decorator to
// surface pending-decision counts inside otherwise-successful tool responses.
func decorateResultWithPatternGuidance(result *gomcp.CallToolResult, hint PatternGuidance) (*gomcp.CallToolResult, error) {
	if result == nil || len(result.Content) == 0 {
		return result, nil
	}
	textContent, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		return result, nil
	}
	mergedText, err := mergePatternGuidanceJSON(textContent.Text, hint)
	if err != nil {
		return nil, err
	}
	decorated := *result
	decorated.Content = append([]gomcp.Content(nil), result.Content...)
	decorated.Content[0] = gomcp.TextContent{
		Type: textContent.Type,
		Text: mergedText,
	}
	return &decorated, nil
}

func (t *DaemonTool) EscalationHintCounter() escalationHintCounter {
	if t == nil || t.observe.escalationProvider == nil {
		return nil
	}
	counter, ok := t.observe.escalationProvider.(escalationHintCounter)
	if !ok {
		return nil
	}
	return counter
}

// WorkerLaneSnapshotter exposes a cached, lane-grouping view over the daemon's
// live worker lister so the host can inject a neutral execution-lane snapshot
// into worker-lane-aware plugin tool requests. Returns nil when no worker
// lister is wired (e.g. local-only boot with no executors). The snapshotter is
// built once and cached so its TTL cache is shared across tool calls.
func (t *DaemonTool) WorkerLaneSnapshotter() workerLaneSnapshotter {
	if t == nil || t.queue.workerLister == nil {
		return nil
	}
	t.queue.workerLaneOnce.Do(func() {
		t.queue.workerLaneSnapshotter = NewWorkerLaneSnapshotter(t.queue.workerLister, DefaultWorkerLaneTTL)
		t.queue.workerLaneSnapshotter.validateBindings = t.validateBindings
	})
	return t.queue.workerLaneSnapshotter
}

var _ escalation.PendingCountProvider = (*escalation.Store)(nil)
