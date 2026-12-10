package escalation

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

var ErrPendingReaderUnavailable = errors.New("pending escalations unavailable")

// PendingReport is the public projection of the project's unresolved inbox.
type PendingReport struct {
	Count       int             `json:"count"`
	Escalations []PendingRecord `json:"escalations"`
}

type PendingRecord struct {
	ID           string            `json:"id"`
	TaskID       string            `json:"task_id"`
	Title        string            `json:"title,omitempty"`
	ExecutorName string            `json:"executor_name,omitempty"`
	Model        string            `json:"model,omitempty"`
	GateName     string            `json:"gate_name,omitempty"`
	AttemptCount int               `json:"attempt_count,omitempty"`
	Question     string            `json:"question"`
	Options      []string          `json:"options,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
}

type pendingProvider interface {
	ListPendingEscalations(context.Context) ([]*Escalation, error)
}

// PendingReader shares one projection across the project inbox surfaces.
type PendingReader struct {
	provider pendingProvider
	title    func(context.Context, string) (string, error)
	validate func(string) error
}

func NewPendingReader(provider pendingProvider, title func(context.Context, string) (string, error), validate func(string) error) *PendingReader {
	return &PendingReader{provider: provider, title: title, validate: validate}
}

func (r *PendingReader) Read(ctx context.Context) (PendingReport, error) {
	if r != nil && r.validate != nil {
		if err := r.validate("worker escalations"); err != nil {
			return PendingReport{}, err
		}
	}
	if r == nil || r.provider == nil {
		return PendingReport{}, fmt.Errorf("%w: select a project with a configured daemon owner", ErrPendingReaderUnavailable)
	}
	report, err := r.read(ctx, true)
	if err != nil {
		return PendingReport{}, err
	}
	if r.validate != nil {
		if err := r.validate("worker escalations"); err != nil {
			return PendingReport{}, err
		}
	}
	return report, nil
}

// ReadLegacy preserves the daemon alias's admission and best-effort enrichment.
// The daemon handler owns its existing preflight and response decoration.
func (r *PendingReader) ReadLegacy(ctx context.Context) (PendingReport, error) {
	return r.read(ctx, false)
}

func (r *PendingReader) read(ctx context.Context, enforceTitleBinding bool) (PendingReport, error) {
	report := PendingReport{Escalations: []PendingRecord{}}
	if r == nil || r.provider == nil {
		return report, nil
	}
	pending, err := r.provider.ListPendingEscalations(ctx)
	if err != nil {
		return PendingReport{}, err
	}
	report.Escalations = make([]PendingRecord, 0, len(pending))
	for _, esc := range pending {
		row := PendingRecord{
			ID:           esc.ID,
			TaskID:       esc.TaskID,
			ExecutorName: esc.ExecutorName,
			Model:        esc.Metadata["model"],
			GateName:     esc.Metadata["gate_name"],
			Question:     esc.Question,
			Options:      slices.Clone(esc.Options),
			Metadata:     maps.Clone(esc.Metadata),
			CreatedAt:    esc.CreatedAt,
		}
		if attempts := esc.Metadata["attempt_count"]; attempts != "" {
			_, _ = fmt.Sscanf(attempts, "%d", &row.AttemptCount)
		}
		if r.title != nil && esc.TaskID != "" {
			title, err := r.title(ctx, esc.TaskID)
			var restart interface{ DaemonRestartRequired() bool }
			if enforceTitleBinding && errors.As(err, &restart) && restart.DaemonRestartRequired() {
				return PendingReport{}, err
			}
			if err == nil {
				row.Title = title
			}
		}
		if row.Model == "" {
			row.Model = esc.Metadata["engine"]
		}
		report.Escalations = append(report.Escalations, row)
	}
	report.Count = len(report.Escalations)
	return report, nil
}
