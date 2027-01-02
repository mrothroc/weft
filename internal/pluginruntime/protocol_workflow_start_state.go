package pluginruntime

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// protocolWorkflowStartStateResolver asks the active plugin where a dispatched
// workflow should start (ADR 0015). It lives in internal/pluginruntime — the
// package that already owns every daemon-component protocol client — because
// internal/pluginruntime imports internal/mcp, so the mcp
// WorkflowStartStateResolver interface must be declared there and implemented
// here. internal/mcp does not import internal/pluginruntime, so the interface
// cannot live beside this implementation.
type protocolWorkflowStartStateResolver struct {
	router *plugin.ComponentRouter
}

var _ mcp.WorkflowStartStateResolver = (*protocolWorkflowStartStateResolver)(nil)

// NewProtocolWorkflowStartStateResolver returns a resolver backed by router, or
// nil when router is nil (mirroring the other NewProtocol* constructors). A nil
// resolver means "this host cannot ask" — the caller must treat that as
// mcp.WorkflowStartResolverUnavailable, NOT as a plugin-side method absence.
func NewProtocolWorkflowStartStateResolver(router *plugin.ComponentRouter) mcp.WorkflowStartStateResolver {
	if router == nil {
		return nil
	}
	return &protocolWorkflowStartStateResolver{router: router}
}

// ResolveWorkflowStartState routes the ask to the daemon component and maps the
// wire result to the neutral answer. Protocol errors propagate with Details
// intact (routedFault unwraps to the original ProtocolError), so the caller can
// classify method-absence versus decline without parsing text.
//
// A successful response whose start_state is empty is refused HERE rather than
// returned: an empty StartState is not a usable mapping, and silently passing
// it on would let a caller mistake a malformed answer for "no meaningful start
// state" — exactly the collapse the protocol must prevent.
func (p *protocolWorkflowStartStateResolver) ResolveWorkflowStartState(ctx context.Context, req mcp.WorkflowStartStateRequest) (mcp.WorkflowStartStateAnswer, error) {
	params := daemonproto.WorkflowStartStateParams{
		TaskID:        req.TaskID,
		Status:        req.Status,
		RecordedState: req.RecordedState,
	}
	var out daemonproto.WorkflowStartStateResult
	if req.FreshAdhoc {
		if err := p.router.ValidateBindings(daemonproto.MethodWorkflowStartState); err != nil {
			return mcp.WorkflowStartStateAnswer{}, err
		}
		binding := p.router.Binding("daemon")
		if err := binding.Validate(); err != nil {
			return mcp.WorkflowStartStateAnswer{}, err
		}
		for _, capability := range binding.Capabilities {
			if req.AllowRecovery && capability.Name == daemonproto.StageRecoveryCapability {
				params.StageRecoveryVersion = 1
			}
			if capability.Name == daemonproto.AdhocEntryCapability {
				params.AdhocEntryVersion = daemonproto.AdhocEntryVersion
			}
		}
	}
	if params.AdhocEntryVersion == 0 {
		params.StageRecoveryVersion = 0
	}
	if params.AdhocEntryVersion != 0 {
		var raw json.RawMessage
		if err := routeDaemon(ctx, p.router, daemonproto.MethodWorkflowStartState, params, &raw); err != nil {
			return mcp.WorkflowStartStateAnswer{}, err
		}
		if err := daemonproto.DecodeClosed(raw, &out); err != nil {
			return mcp.WorkflowStartStateAnswer{}, err
		}
		if out.StageRecoveryVersion != params.StageRecoveryVersion || out.Recovery != nil && (params.StageRecoveryVersion != 1 || out.Source != daemonproto.WorkflowStartSourceProviderResume) {
			return mcp.WorkflowStartStateAnswer{}, fmt.Errorf("invalid recovery reply")
		}
		if out.AdhocEntryVersion != params.AdhocEntryVersion || (out.Source != daemonproto.WorkflowStartSourceStatusMatch && out.Source != daemonproto.WorkflowStartSourceInitial && out.Source != daemonproto.WorkflowStartSourceProviderResume) {
			return mcp.WorkflowStartStateAnswer{}, fmt.Errorf("provider did not confirm ad hoc workflow entry")
		}
	} else if err := routeSchedulerPolicy(ctx, p.router, req.Scheduler, daemonproto.MethodWorkflowStartState, params, &out); err != nil {
		return mcp.WorkflowStartStateAnswer{}, err
	}
	if params.StageRecoveryVersion == 0 && (out.Recovery != nil || out.StageRecoveryVersion != 0) {
		return mcp.WorkflowStartStateAnswer{}, fmt.Errorf("unsolicited recovery reply")
	}
	if out.StartState == "" {
		return mcp.WorkflowStartStateAnswer{}, &plugin.ProtocolError{
			Code:    daemonproto.CodeWorkflowStartDeclined,
			Message: "plugin returned an empty start_state",
			Details: map[string]any{daemonproto.ErrorKindDetailKey: daemonproto.ErrorKindWorkflowStartDeclined},
		}
	}
	return mcp.WorkflowStartStateAnswer{Recovery: out.Recovery, RecoveryEnabled: out.StageRecoveryVersion == 1, EntryChecked: params.AdhocEntryVersion != 0, StartState: out.StartState, Source: out.Source, ProcessName: out.ProcessName}, nil
}
