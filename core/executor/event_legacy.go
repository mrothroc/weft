package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
)

// LegacyEventPorts holds private, already guarded physical capabilities. Nil
// optional ports retain absence; no adapter fabricates durable persistence.
type LegacyEventPorts struct {
	RunStates   RunStateStore
	Source      TaskSource
	Checkpoints CheckpointStore
	Provisioner Provisioner
	Metrics     MetricsCollector
}

// LegacyEventSink maps one envelope to today's acknowledged reporter operation.
// It is not a durable event log and cannot select/prepare a terminal outcome.
type LegacyEventSink struct {
	ports   LegacyEventPorts
	binding LeaseBinding
}

func NewLegacyEventSink(binding LeaseBinding, ports LegacyEventPorts) *LegacyEventSink {
	return &LegacyEventSink{ports: ports, binding: binding}
}
func (s *LegacyEventSink) Deliver(ctx context.Context, e RunEvent) (EventReceipt, error) {
	if err := e.Validate(); err != nil {
		return EventReceipt{}, err
	}
	binding, ok := LeaseBindingFromContext(ctx)
	if !ok || !binding.Equal(s.binding) || e.RunID != binding.Run.RunID || e.Attempt != binding.Run.Attempt || e.LeaseGeneration != binding.Lease.Generation {
		return EventReceipt{}, ErrInvalidRunBinding
	}
	if e.Durability == "required" && e.EvidenceLevel != "host-observed" {
		return EventReceipt{}, errors.New("untrusted control evidence")
	}
	switch e.Kind {
	case "lease_ack", "progress", "state_ack", "gate_evaluation", "output_tail", "terminal_outcome":
		if s.ports.Source == nil {
			return EventReceipt{}, errors.New("task source capability unavailable")
		}
	}
	var err error
	switch e.Kind {
	case "run_state_mutation":
		err = s.deliverRunState(ctx, e)
	case "lease_ack":
		err = s.ports.Source.AckTask(ctx, binding.Lease.Token)
	case "progress":
		var p eventProgress
		err = json.Unmarshal(e.Payload, &p)
		if err == nil {
			err = s.ports.Source.Progress(ctx, binding.Lease.Token, p.Percentage, p.Message)
		}
	case "state_ack":
		var p TerminalEntry
		err = json.Unmarshal(e.Payload, &p)
		if err == nil {
			if state, ok := s.ports.Source.(WorkflowStateReporter); ok {
				err = state.EnterWorkflowState(ctx, binding.Lease.Token, p.From, p.State)
			} else {
				err = errors.New("workflow state capability unavailable")
			}
		}
	case "gate_evaluation":
		var p GateEvaluationRecord
		err = json.Unmarshal(e.Payload, &p)
		if err == nil {
			if audit, ok := s.ports.Source.(GateEvaluationRecorder); ok {
				err = audit.RecordGateEvaluation(ctx, p)
			} else {
				err = errors.New("gate audit capability unavailable")
			}
		}
	case "output_tail":
		var p struct{ Output string }
		err = json.Unmarshal(e.Payload, &p)
		if err == nil {
			if output, ok := s.ports.Source.(OutputReporter); ok {
				err = output.ReportOutput(ctx, binding.Lease.Token, p.Output)
			} else {
				err = errors.New("output capability unavailable")
			}
		}
	case "terminal_outcome":
		err = s.deliverTerminal(ctx, e)
	case "checkpoint_save", "checkpoint_clear":
		err = s.deliverCheckpoint(ctx, e)
	case "workspace_disposition", "recovery_hold":
		err = s.deliverDisposition(ctx, e)
	case "gate_metrics":
		if s.ports.Metrics == nil {
			return s.deliverObservation(e)
		}
		err = s.deliverMetrics(ctx, e)
	default:
		if e.Durability == "required" {
			return EventReceipt{}, errors.New("required event capability unavailable")
		}
		return s.deliverObservation(e)
	}
	if err != nil {
		return EventReceipt{}, err
	}
	copy, err := FreezeRunEvent(e)
	if err != nil {
		return EventReceipt{}, err
	}
	return EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "legacy-operation-acknowledged", Event: &copy}, nil
}
func (s *LegacyEventSink) deliverTerminal(ctx context.Context, e RunEvent) error {
	var p terminalEventPayload
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	if prepared := preparedRunEventFromContext(ctx); prepared != nil {
		p.ProcessDrain = CloneDrainEvidence(prepared.payload.ProcessDrain)
	}
	if err := validatePreparedRunEvent(ctx, p.TerminalPayload); err != nil {
		return err
	}
	// Validate the wire operation, then forward an isolated copy of the frozen
	// operation. JSON cannot preserve every Go nil/empty distinction or raw
	// byte spelling; those must not change the admitted delivery capability.
	p.TerminalPayload = cloneLegacyProjection(preparedRunEventFromContext(ctx).payload, false)
	switch p.Kind {
	case TerminalReportComplete:
		return s.ports.Source.Complete(ctx, s.binding.Lease.Token, p.Result)
	case TerminalReportFail:
		if port, ok := s.ports.Source.(ProcessDrainReporter); ok && p.ProcessDrain != nil {
			return port.FailWithDrain(ctx, s.binding.Lease.Token, p.Reason, *CloneDrainEvidence(p.ProcessDrain))
		}
		return s.ports.Source.Fail(ctx, s.binding.Lease.Token, p.Reason)
	case TerminalReportEscalate:
		if port, ok := s.ports.Source.(ProcessDrainReporter); ok && p.ProcessDrain != nil {
			return port.EscalateWithDrain(ctx, s.binding.Lease.Token, p.Event, *CloneDrainEvidence(p.ProcessDrain))
		}
		return s.ports.Source.Escalate(ctx, s.binding.Lease.Token, p.Event)
	default:
		return errors.New("invalid selected terminal kind")
	}
}
func (s *LegacyEventSink) deliverCheckpoint(ctx context.Context, e RunEvent) error {
	if s.ports.Checkpoints == nil {
		return errors.New("checkpoint capability unavailable")
	}
	if e.Kind == "checkpoint_clear" {
		return s.ports.Checkpoints.DeleteCheckpoint(ctx, s.binding.TaskID)
	}
	var cp GateCheckpoint
	if err := json.Unmarshal(e.Payload, &cp); err != nil {
		return err
	}
	if cp.TaskID != s.binding.TaskID || (cp.ExecutionID != "" && cp.ExecutionID != s.binding.ExecutionID) || (cp.LeaseGeneration != "" && cp.LeaseGeneration != s.binding.Lease.Generation) {
		return ErrInvalidRunBinding
	}
	// Checkpoints have no terminal capability template. Canonical JSON null
	// means absent raw data, just as it already does for ordinary slices.
	cp = cloneLegacyProjection(cp, true)
	cp.LeaseToken = s.binding.Lease.Token
	return s.ports.Checkpoints.SaveCheckpoint(ctx, cp)
}
func (s *LegacyEventSink) deliverDisposition(ctx context.Context, e RunEvent) error {
	var p eventDisposition
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	recorder, ok := s.ports.Provisioner.(WorkspaceDispositionRecorder)
	if !ok {
		return errors.New("workspace disposition capability unavailable")
	}
	return recorder.RecordWorkspaceDisposition(ctx, p.Workspace, p.Value)
}
func (s *LegacyEventSink) deliverMetrics(ctx context.Context, e RunEvent) error {
	if s.ports.Metrics == nil {
		return nil
	}
	var p eventGateMetrics
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return err
	}
	return s.ports.Metrics.RecordGateResult(ctx, p.TaskID, p.GateName, p.Result)
}
func (s *LegacyEventSink) deliverObservation(e RunEvent) (EventReceipt, error) {
	copy, err := FreezeRunEvent(e)
	if err != nil {
		return EventReceipt{}, err
	}
	return EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: "local-observation-only", Event: &copy}, nil
}

// cloneLegacyProjection isolates private operation data without another JSON
// round trip. For untemplated writes, null RawMessages use the same absent-value
// representation as JSON's ordinary nil slices. Frozen terminal templates keep
// their exact raw bytes, including explicit null, and nil/empty collection shape.
func cloneLegacyProjection[T any](value T, nullIsAbsent bool) T {
	return cloneLegacyValue(reflect.ValueOf(value), nullIsAbsent).Interface().(T)
}

func cloneLegacyValue(value reflect.Value, nullIsAbsent bool) reflect.Value {
	if nullIsAbsent && value.Type() == reflect.TypeFor[json.RawMessage]() && bytes.Equal(bytes.TrimSpace(value.Bytes()), []byte("null")) {
		return reflect.Zero(value.Type())
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		out := reflect.New(value.Type()).Elem()
		if value.Kind() == reflect.Pointer {
			out.Set(reflect.New(value.Type().Elem()))
			out.Elem().Set(cloneLegacyValue(value.Elem(), nullIsAbsent))
		} else {
			out.Set(cloneLegacyValue(value.Elem(), nullIsAbsent))
		}
		return out
	case reflect.Slice:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		out := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for i := range value.Len() {
			out.Index(i).Set(cloneLegacyValue(value.Index(i), nullIsAbsent))
		}
		return out
	case reflect.Map:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		out := reflect.MakeMapWithSize(value.Type(), value.Len())
		iter := value.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), cloneLegacyValue(iter.Value(), nullIsAbsent))
		}
		return out
	case reflect.Struct:
		out := reflect.New(value.Type()).Elem()
		out.Set(value)
		for i := range value.NumField() {
			if value.Field(i).CanInterface() {
				out.Field(i).Set(cloneLegacyValue(value.Field(i), nullIsAbsent))
			}
		}
		return out
	default:
		return value
	}
}
