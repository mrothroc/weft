package service

import (
	"fmt"
	"strings"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TaskWSJFEdit records explicit scoring intent. Nil factor pointers keep the
// snapshot values. Clear removes the whole scorecard.
type TaskWSJFEdit struct {
	UserValue       *int
	TimeCriticality *int
	RiskReduction   *int
	JobSize         *int
	AgentID         string
	AgentSupplied   bool
	Clear           bool
}

func (e TaskWSJFEdit) HasFactors() bool {
	return e.UserValue != nil || e.TimeCriticality != nil || e.RiskReduction != nil || e.JobSize != nil
}

func (e TaskWSJFEdit) Present() bool {
	return e.Clear || e.HasFactors()
}

func (e TaskWSJFEdit) resolve(current *model.TaskWSJF) (**model.TaskWSJF, error) {
	if !e.Present() {
		return nil, nil
	}
	var score *model.TaskWSJF
	if e.Clear {
		if e.HasFactors() {
			return nil, fmt.Errorf("clear_wsjf cannot be combined with factors: %w", model.ErrInvalid)
		}
		return &score, nil
	}

	actor := strings.TrimSpace(e.AgentID)
	if actor == "" {
		return nil, fmt.Errorf("agent_id is required to score a task: %w", model.ErrInvalid)
	}
	factors := model.WSJFFactors{}
	if current != nil {
		factors = current.WSJFFactors
	}
	for _, factor := range []struct {
		name   string
		update *int
		value  *int
	}{
		{"wsjf_user_value", e.UserValue, &factors.UserValue},
		{"wsjf_time_criticality", e.TimeCriticality, &factors.TimeCriticality},
		{"wsjf_risk_reduction", e.RiskReduction, &factors.RiskReduction},
		{"wsjf_job_size", e.JobSize, &factors.JobSize},
	} {
		if factor.update != nil {
			*factor.value = *factor.update
		} else if current == nil {
			return nil, fmt.Errorf("initial score requires all four factors, missing %s: %w", factor.name, model.ErrInvalid)
		}
		if *factor.value < 1 || *factor.value > 10 {
			return nil, fmt.Errorf("%s must be an integer from 1 to 10: %w", factor.name, model.ErrInvalid)
		}
	}
	score = &model.TaskWSJF{WSJFFactors: factors, ScoredBy: actor, ScoredAt: time.Now().UTC()}
	return &score, nil
}

// WithTaskWSJF applies caller-supplied factors during task creation.
func WithTaskWSJF(edit TaskWSJFEdit) CreateOption {
	return func(cfg *createOptions) { cfg.wsjf = edit }
}

// WithImportedTaskWSJF preserves attribution from a portable task record.
func WithImportedTaskWSJF(score *model.TaskWSJF) CreateOption {
	return func(cfg *createOptions) { cfg.importedWSJF = score }
}

func (cfg createOptions) applyWSJF(p *model.CreateTask) error {
	p.Score = nil
	if imported := cfg.importedWSJF; imported != nil {
		if err := model.ValidateWSJFFactors(&imported.WSJFFactors); err != nil {
			return err
		}
		if strings.TrimSpace(imported.ScoredBy) == "" || imported.ScoredAt.IsZero() {
			return fmt.Errorf("imported WSJF requires wsjf_scored_by and wsjf_scored_at: %w", model.ErrInvalid)
		}
		p.Score = imported
		return nil
	}
	switch {
	case cfg.wsjf.Clear:
		return fmt.Errorf("clear_wsjf is only supported on update: %w", model.ErrInvalid)
	case !cfg.wsjf.HasFactors() && (cfg.wsjf.AgentSupplied || cfg.wsjf.AgentID != ""):
		return fmt.Errorf("agent_id on create requires all four WSJF factors: %w", model.ErrInvalid)
	}
	if cfg.wsjf.HasFactors() {
		score, err := cfg.wsjf.resolve(nil)
		if err != nil {
			return err
		}
		p.Score = *score
	}
	return nil
}
