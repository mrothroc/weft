package executor

import (
	"context"
	"encoding/json"
	"errors"
)

type eventProgress struct {
	Percentage int    `json:"percentage"`
	Message    string `json:"message"`
}
type terminalEventPayload struct {
	TerminalPayload
	ResultReference        any               `json:"result_reference"`
	ResultAbsenceReason    string            `json:"result_absence_reason,omitempty"`
	ResultValidation       string            `json:"result_validation,omitempty"`
	ResultDirty            bool              `json:"result_dirty,omitempty"`
	ResultObservationError string            `json:"result_observation_error,omitempty"`
	ArtifactRecovery       *ArtifactRecovery `json:"artifact_recovery,omitempty"`
	SnapshotStatus         SnapshotStatus    `json:"snapshot_status,omitempty"`
	SnapshotDeadline       bool              `json:"snapshot_deadline_exceeded,omitempty"`
}

// SinkTaskSource forwards reports to an admitted session, never selecting outcomes.
type SinkTaskSource struct{ session *RunEventSession }

func (s *SinkTaskSource) AckTask(ctx context.Context, token string) error {
	if token != s.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	_, err := s.session.emit(ctx, "lease_ack", map[string]any{"requested": true})
	return err
}
func (s *SinkTaskSource) Progress(ctx context.Context, token string, pct int, message string) error {
	if token != s.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	_, err := s.session.emit(ctx, "progress", eventProgress{pct, message})
	return err
}
func (s *SinkTaskSource) terminal(ctx context.Context, p TerminalPayload) error {
	// Legacy physical methods omit neutral metadata. Only the existing frozen
	// capability supplies it; raw event validation remains exact downstream.
	if prepared := preparedRunEventFromContext(ctx); prepared != nil {
		if p.ProcessDrain != nil && !SameDrainEvidence(p.ProcessDrain, prepared.payload.ProcessDrain) {
			return errors.New("process annotation differs from frozen report")
		}
		p.Diagnostic = cloneLegacyProjection(prepared.payload.Diagnostic, false)
		p.ProcessDrain = CloneDrainEvidence(prepared.payload.ProcessDrain)
	}
	if err := validatePreparedRunEvent(ctx, p); err != nil {
		return err
	}
	ref := p.Result.WorkspaceResultRef
	if p.Kind == TerminalReportComplete && s.session.requireResult && ref == nil {
		return &SinkDeliveryError{Kind: "terminal_outcome", Durability: "required", Err: errors.New("workspace-result Complete lacks validated result reference")}
	}
	payload := terminalEventPayload{TerminalPayload: p, ResultReference: terminalResultReference(ref), ArtifactRecovery: ArtifactRecoveryFromTerminal(p)}
	if ref == nil {
		capability := preparedRunEventFromContext(ctx)
		if capability.candidate != nil {
			payload.ResultReference = terminalResultReference(capability.candidate)
			payload.ResultValidation = "unvalidated-candidate"
			payload.ResultObservationError = capability.observationError
			if capability.candidateObserved {
				payload.ResultValidation = "observed-committed-head"
				payload.ResultDirty = capability.candidateDirty
			}
			if capability.candidateValidated {
				payload.ResultValidation = "validated"
			}
			if p.Kind == TerminalReportComplete {
				return &SinkDeliveryError{Kind: "terminal_outcome", Durability: "required", Err: errors.New("managed Complete lacks validated result reference")}
			}
		} else {
			payload.ResultAbsenceReason = NoWorkspaceResult
			if p.Kind == TerminalReportComplete {
				summary := p.Result.Completion
				switch {
				case UsesProviderReportedCompletion(ctx):
					payload.ResultAbsenceReason = ProviderReportedResult
				case summary != nil && summary.ResultAbsenceReason != "" && summary.ResultAbsenceReason != ProviderReportedResult:
					payload.ResultAbsenceReason = summary.ResultAbsenceReason
				}
			}
		}
	} else {
		payload.ResultValidation = "validated"
	}
	if snapshot := preparedRunEventFromContext(ctx).snapshot; p.Kind != TerminalReportComplete && snapshot != nil {
		payload.SnapshotStatus = snapshot.Status
		payload.SnapshotDeadline = snapshot.DeadlineExceeded
		if snapshot.Ref != nil {
			payload.ResultReference = SnapshotResultReference(*snapshot.Ref)
			payload.ResultValidation = UncommittedSnapshotReason
			payload.ResultObservationError = ""
			payload.ResultAbsenceReason = ""
		}
	}
	_, err := s.session.emit(ctx, "terminal_outcome", payload)
	return err
}
func (s *SinkTaskSource) Complete(ctx context.Context, token string, result RunResult) error {
	if token != s.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	return s.terminal(ctx, TerminalPayload{Kind: TerminalReportComplete, Result: result})
}
func (s *SinkTaskSource) Fail(ctx context.Context, token, reason string) error {
	if token != s.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	return s.terminal(ctx, TerminalPayload{Kind: TerminalReportFail, Reason: reason})
}
func (s *SinkTaskSource) Escalate(ctx context.Context, token string, event EscalationEvent) error {
	if token != s.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	return s.terminal(ctx, TerminalPayload{Kind: TerminalReportEscalate, Event: event})
}

type sinkOutput struct{ session *RunEventSession }

func (s *sinkOutput) ReportOutput(ctx context.Context, token, output string) error {
	if token != s.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	_, err := s.session.emit(ctx, "output_tail", struct{ Output string }{output})
	return err
}

type sinkState struct{ session *RunEventSession }

func (s *sinkState) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	if token != s.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	s.session.mu.Lock()
	s.session.visits++
	visit := s.session.visits
	s.session.mu.Unlock()
	data, err := json.Marshal(struct {
		From  string `json:"from"`
		State string `json:"state"`
		Visit uint64 `json:"visit"`
	}{from, state, visit})
	if err != nil {
		return err
	}
	_, err = s.session.Deliver(ctx, RunEvent{Kind: "state_ack", Stage: &state, Payload: data})
	if err == nil {
		s.session.mu.Lock()
		copy := state
		s.session.stage = &copy
		s.session.mu.Unlock()
	}
	return err
}

type sinkAudit struct{ session *RunEventSession }

func (s *sinkAudit) RecordGateEvaluation(ctx context.Context, p GateEvaluationRecord) error {
	_, err := s.session.emit(ctx, "gate_evaluation", p)
	return err
}

// NewSinkTaskSource preserves optional output/state/audit presence AND absence.
func NewSinkTaskSource(session *RunEventSession, capabilities TaskSource) (source TaskSource) {
	defer func() {
		if _, ok := capabilities.(ProcessDrainReporter); ok {
			source = PreserveProcessDrainPort(source, &sinkDrainSource{&SinkTaskSource{session}})
		}
	}()
	base := &SinkTaskSource{session}
	out := &sinkOutput{session}
	state := &sinkState{session}
	audit := &sinkAudit{session}
	_, o := capabilities.(OutputReporter)
	_, s := capabilities.(WorkflowStateReporter)
	_, a := capabilities.(GateEvaluationRecorder)
	switch {
	case o && s && a:
		return struct {
			*SinkTaskSource
			*sinkOutput
			*sinkState
			*sinkAudit
		}{base, out, state, audit}
	case o && s:
		return struct {
			*SinkTaskSource
			*sinkOutput
			*sinkState
		}{base, out, state}
	case o && a:
		return struct {
			*SinkTaskSource
			*sinkOutput
			*sinkAudit
		}{base, out, audit}
	case s && a:
		return struct {
			*SinkTaskSource
			*sinkState
			*sinkAudit
		}{base, state, audit}
	case o:
		return struct {
			*SinkTaskSource
			*sinkOutput
		}{base, out}
	case s:
		return struct {
			*SinkTaskSource
			*sinkState
		}{base, state}
	case a:
		return struct {
			*SinkTaskSource
			*sinkAudit
		}{base, audit}
	default:
		return base
	}
}

type eventGateMetrics struct {
	TaskID   string      `json:"task_id,omitempty"`
	GateName string      `json:"gate_name"`
	Result   GateMetrics `json:"metrics"`
}

// SinkMetricsCollector projects informational metrics through the same session.
// Aggregate is a read from the existing collector, never an append or fake store.
type SinkMetricsCollector struct {
	session *RunEventSession
	reader  MetricsCollector
}

func NewSinkMetricsCollector(session *RunEventSession, reader MetricsCollector) *SinkMetricsCollector {
	return &SinkMetricsCollector{session, reader}
}
func (s *SinkMetricsCollector) RecordGateResult(ctx context.Context, task, name string, result GateMetrics) error {
	_, err := s.session.emit(ctx, "gate_metrics", eventGateMetrics{task, name, result})
	return err
}
func (s *SinkMetricsCollector) Aggregate(ctx context.Context) (*AggregatedMetrics, error) {
	if s.reader == nil {
		return nil, errors.New("metrics aggregate unavailable")
	}
	return s.reader.Aggregate(ctx)
}

type sinkDrainSource struct{ base *SinkTaskSource }

func (s *sinkDrainSource) FailWithDrain(ctx context.Context, token, reason string, d DrainEvidence) error {
	if token != s.base.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	return s.base.terminal(ctx, TerminalPayload{Kind: TerminalReportFail, Reason: reason, ProcessDrain: CloneDrainEvidence(&d)})
}
func (s *sinkDrainSource) EscalateWithDrain(ctx context.Context, token string, event EscalationEvent, d DrainEvidence) error {
	if token != s.base.session.binding.Lease.Token {
		return ErrInvalidRunBinding
	}
	return s.base.terminal(ctx, TerminalPayload{Kind: TerminalReportEscalate, Event: event, ProcessDrain: CloneDrainEvidence(&d)})
}
