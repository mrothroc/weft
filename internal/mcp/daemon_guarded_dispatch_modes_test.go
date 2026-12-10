package mcp_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func TestGuardedModeRefusalOnMCPAndCLI(t *testing.T) {
	for _, action := range []string{"enqueue", "redispatch"} {
		t.Run(action, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			deps := h.deps()
			if _, err := h.LifecycleBackend(t.Context()); err != nil {
				t.Fatal(err)
			}
			deps.Enqueuer = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method != daemonproto.MethodDispatchLifecycleContract {
					return h.provider.Invoke(ctx, method, raw)
				}
				if _, err := daemonproto.DecodeDispatchLifecycleContractParams(raw); err != nil {
					return nil, err
				}
				contract, err := h.provider.Contract(ctx)
				if err != nil {
					return nil, err
				}
				contract.Version = 2
				return json.Marshal(struct {
					daemonproto.DispatchLifecycleContractResult
					Modes []string `json:"guarded_dispatch_modes"`
				}{contract, []string{daemonproto.DispatchModePoll}})
			}, nil).WithProviderName(h.ProviderName)
			args := dispatchEffectArgs(action)
			if action == "redispatch" {
				h.escalations[len(h.escalations)-1].Metadata["workspace_uri"] = "artifact://previous"
			} else {
				args["target"] = "remote"
			}
			registry := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test"}})
			tool := newReceiptDaemonTool(registry, deps)
			result := callDaemonToolWithCtx(t, tool, t.Context(), args)
			text := daemonResultText(t, result)
			var diagnostic dispatch.AdhocDiagnostic
			if !result.IsError || json.Unmarshal([]byte(text), &diagnostic) != nil || diagnostic.Code != daemonproto.CodeInvalidParams || diagnostic.ErrorKind != daemonproto.ErrorKindDispatchModeUnsupported || diagnostic.Details["rule"] != daemonproto.DispatchModeRule || diagnostic.Details["submission_outcome"] != "not_submitted" || diagnostic.Details["mode"] != daemonproto.DispatchModePush || diagnostic.Details["provider"] != h.ProviderName() || !strings.Contains(text, "[poll]") {
				t.Errorf("unexpected MCP mode refusal: %s", text)
			}
			if action == "enqueue" {
				_, err := tool.DispatchTask(t.Context(), mcp.DispatchParams{TaskID: h.task.ID, Target: "cloud", Executor: "test-exec", Model: "model"})
				if err == nil || !strings.Contains(err.Error(), "guarded push") || !strings.Contains(err.Error(), h.ProviderName()) || !strings.Contains(err.Error(), "[poll]") {
					t.Errorf("unexpected CLI dispatch error: %v", err)
				}
			}
			for _, effect := range []string{"create", "begin", "upload", "reopen", "submit"} {
				if slices.Contains(h.effects, effect) {
					t.Errorf("refusal reached %s: %v", effect, h.effects)
				}
			}
		})
	}
}
