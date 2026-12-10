package service

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// ClaimWithSessionParams is the input DTO for ClaimWithSession.
type ClaimWithSessionParams struct {
	TaskID          string
	AgentID         string
	RepoRoot        string
	BaselineGitSHA  string
	DirtyTreeHash   string
	ExecutionSource string
	Metadata        map[string]string
}

// BeginWorkParams is the input DTO for BeginWork.
type BeginWorkParams struct {
	TaskID          string
	AgentID         string
	RepoRoot        string
	BaselineGitSHA  string
	DirtyTreeHash   string
	ExecutionSource string
	Metadata        map[string]string
}

// ClaimOutcome is the structured result returned by ClaimWithSession and
// BeginWork.
type ClaimOutcome struct {
	Task            *model.Task
	Session         *model.WorkSession
	Resumed         bool
	RequiredPrimers []PrimerRef
	SessionError    error
}

// WithWorkSessionService wires a WorkSessionService onto a TaskService.
func WithWorkSessionService(ws *WorkSessionService) TaskServiceOption {
	return func(s *TaskService) { s.deps.Session.WorkSessions = ws }
}

// ClaimWithSession runs the existing Claim pipeline and attaches a work-session
// row via the wired WorkSessionService.
func (s *TaskService) ClaimWithSession(ctx context.Context, p ClaimWithSessionParams) (*ClaimOutcome, error) {
	if err := requireAgentID(p.AgentID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.TaskID) == "" {
		return nil, fmt.Errorf("task_id is required: %w", model.ErrInvalid)
	}

	if s.deps.Process.PrerequisitePolicy != nil {
		current, err := s.getTaskForLifecycle(ctx, p.TaskID)
		if err != nil {
			return nil, err
		}
		result, perr := s.deps.Process.PrerequisitePolicy.CheckPrerequisites(ctx, current, false)
		if perr != nil {
			return nil, fmt.Errorf("prerequisite policy: %w", perr)
		}
		if !result.MayBegin {
			return &ClaimOutcome{
				RequiredPrimers: result.RequiredPrimers,
			}, fmt.Errorf("%s (required primers: %s): %w",
				result.Reason, formatPrimerRefs(result.RequiredPrimers), model.ErrInvalid)
		}
	}

	task, err := s.Claim(ctx, p.TaskID, p.AgentID)
	if err != nil {
		return nil, err
	}

	outcome := &ClaimOutcome{Task: task}
	if s.deps.Session.WorkSessions == nil {
		return outcome, nil
	}

	ws, resumed, sErr := s.deps.Session.WorkSessions.BeginOrResume(ctx, model.BeginWorkSession{
		AgentID:         p.AgentID,
		TaskID:          p.TaskID,
		RepoRoot:        p.RepoRoot,
		BaselineGitSHA:  p.BaselineGitSHA,
		DirtyTreeHash:   p.DirtyTreeHash,
		ExecutionSource: p.ExecutionSource,
		Metadata:        p.Metadata,
	})
	if sErr != nil {
		s.logger.Warn("ClaimWithSession: lifecycle claim succeeded but session attach failed; retry via BeginWork",
			"task_id", p.TaskID, "agent_id", p.AgentID, "error", sErr)
		outcome.SessionError = sErr
		return outcome, nil
	}
	outcome.Session = ws
	outcome.Resumed = resumed
	return outcome, nil
}

// BeginWork routes manual / agent-managed work through the same session-start
// service as ClaimWithSession.
func (s *TaskService) BeginWork(ctx context.Context, p BeginWorkParams) (*ClaimOutcome, error) {
	if err := requireAgentID(p.AgentID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.TaskID) == "" {
		return nil, fmt.Errorf("task_id is required: %w", model.ErrInvalid)
	}

	current, err := s.getTaskForLifecycle(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}

	alreadyOwned := current.Status == model.TaskStatusClaimed || current.Status == model.TaskStatusInProgress
	if alreadyOwned {
		if !taskpolicy.CanOverrideClaimOwner(current.ClaimedBy, p.AgentID) {
			return nil, fmt.Errorf("task %s is already claimed by %q (not %q): %w",
				p.TaskID, current.ClaimedBy, p.AgentID, model.ErrConflict)
		}
		outcome := &ClaimOutcome{Task: current}
		if s.deps.Session.WorkSessions == nil {
			return outcome, nil
		}
		ws, resumed, sErr := s.deps.Session.WorkSessions.BeginOrResume(ctx, model.BeginWorkSession{
			AgentID:         p.AgentID,
			TaskID:          p.TaskID,
			RepoRoot:        p.RepoRoot,
			BaselineGitSHA:  p.BaselineGitSHA,
			DirtyTreeHash:   p.DirtyTreeHash,
			ExecutionSource: p.ExecutionSource,
			Metadata:        p.Metadata,
		})
		if sErr != nil {
			s.logger.Warn("BeginWork: same-agent resume path failed to attach session",
				"task_id", p.TaskID, "agent_id", p.AgentID, "error", sErr)
			outcome.SessionError = sErr
			return outcome, nil
		}
		outcome.Session = ws
		outcome.Resumed = resumed
		return outcome, nil
	}

	return s.ClaimWithSession(ctx, ClaimWithSessionParams(p))
}

// WorkSessions returns the wired WorkSessionService, or nil when unwired.
func (s *TaskService) WorkSessions() *WorkSessionService {
	return s.deps.Session.WorkSessions
}

func requireAgentID(agentID string) error {
	if strings.TrimSpace(agentID) == "" {
		return fmt.Errorf("agent_id is required: %w", model.ErrInvalid)
	}
	return nil
}

func formatPrimerRefs(refs []PrimerRef) string {
	if len(refs) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(refs))
	for _, r := range refs {
		parts = append(parts, fmt.Sprintf("%s(%s)", r.Type, r.State))
	}
	return strings.Join(parts, ", ")
}
