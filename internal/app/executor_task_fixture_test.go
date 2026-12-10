//go:build unix

package app

import (
	"context"
	"encoding/json"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

type resolutionHydrator struct{}

func (resolutionHydrator) Hydrate(_ context.Context, values map[string]any) (*executor.Quest, error) {
	id, _ := values["task_id"].(string)
	return &executor.Quest{Task: executor.TaskIdentity{ID: id, Title: "Opaque fixture", Description: "opaque work"}}, nil
}

type resolutionTaskPolicy struct {
	dispatch.DispatchLifecycle
	root, current string
	fingerprint   string
	calls         []string
	driver        *adhocpolicy.Provider
}

func (p *resolutionTaskPolicy) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: "item", Title: "Opaque fixture", Status: "opaque"}, nil
}
func (p *resolutionTaskPolicy) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "opaque", nil
}
func (p *resolutionTaskPolicy) ResolveWorkflowStartState(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return dispatch.WorkflowStartStateAnswer{StartState: p.current, ProcessName: "opaque", Source: "recorded_state"}, nil
}

// The host performs admission; this fixture mocks only opaque task policy.
func (p *resolutionTaskPolicy) call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == daemonproto.MethodTaskRangePosition {
		return json.Marshal(daemonproto.TaskRangePosition{Version: 1, TaskID: "item", StoreID: "fixture-store", Status: "opaque", RecordedState: &p.current, ReceiptID: "initial-receipt", UpdatedAt: time.Now().UTC(), ProcessName: "opaque", DefinitionFingerprint: p.fingerprint})
	}
	if p.driver == nil {
		p.driver = adhocpolicy.New(daemonproto.AdhocAttachmentScope{Audience: "fixture-owner", ProviderNamespace: "namespace", StoreID: "fixture-store", ProviderPartition: "partition", SourceRoot: p.root}, func(ctx context.Context, params daemonproto.AdhocEffectParams) (string, error) {
			kind := params.Operation.Kind
			p.calls = append(p.calls, kind)

			if kind == "state" {
				var command struct {
					State string `json:"state"`
				}
				if err := json.Unmarshal(params.Operation.Command, &command); err != nil {
					return "", err
				}
				p.current = command.State
			}
			switch kind {
			case "reserve":
				return "reserved", nil
			case "release":
				return "closed", nil
			case "complete", "fail", "escalate":
				return "closing", nil
			default:
				return "active", nil
			}
		})
	}
	return p.driver.Call(ctx, method, raw)
}
