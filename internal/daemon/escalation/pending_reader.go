package escalation

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"wefthq.dev/weft/core/executor"
)

var ErrPendingReaderUnavailable = errors.New("pending escalations unavailable")

// PendingReport is the public projection of the project's unresolved inbox.
type PendingReport struct {
	Count               int                         `json:"count"`
	Escalations         []PendingRecord             `json:"escalations"`
	EnvironmentProblems []PendingEnvironmentProblem `json:"environment_problems,omitempty"`
}

// PendingEnvironmentProblem is the inbox projection of a committed environment
// report. It is deliberately separate from human-review escalations.
type PendingEnvironmentProblem struct {
	Source     string `json:"source,omitempty"`
	RunID      string `json:"run_id"`
	Attempt    uint64 `json:"attempt,omitempty"`
	Execution  string `json:"execution_id,omitempty"`
	Generation string `json:"generation,omitempty"`
	ProjectID  string `json:"project_id,omitempty"`
	TaskID     string `json:"task_id,omitempty"`
	OccurredAt string `json:"occurred_at,omitempty"`
	Kind       string `json:"kind"`
	Detail     string `json:"detail"`
}

// PendingEnvironmentProblemSource supplies the environment-problem section.
// supported=false omits the section for providers without the capability;
// a failed supported read is returned as an error, never as absence.
type PendingEnvironmentProblemSource interface {
	PendingEnvironmentProblems(context.Context) (items []PendingEnvironmentProblem, supported bool, err error)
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
	RunID        string            `json:"run_id,omitempty"`
	Placement    string            `json:"placement,omitempty"`
	ParkedHead   string            `json:"parked_head,omitempty"`
	AgeSeconds   int64             `json:"age_seconds,omitempty"`
}

type pendingProvider interface {
	ListPendingEscalations(context.Context) ([]*Escalation, error)
}

// PendingReader shares one projection across the project inbox surfaces.
type PendingReader struct {
	provider            pendingProvider
	title               func(context.Context, string) (string, error)
	validate            func(string) error
	environmentProblems PendingEnvironmentProblemSource
	// Now supplies the projection's clock so tests pin age deterministically.
	// NewPendingReader defaults it to time.Now; a nil value falls back to time.Now.
	Now func() time.Time
}

func NewPendingReader(provider pendingProvider, title func(context.Context, string) (string, error), validate func(string) error) *PendingReader {
	return &PendingReader{provider: provider, title: title, validate: validate, Now: time.Now}
}

// WithEnvironmentProblems attaches the optional environment-problem section.
func (r *PendingReader) WithEnvironmentProblems(source PendingEnvironmentProblemSource) *PendingReader {
	if r != nil {
		r.environmentProblems = source
	}
	return r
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
	if r.validate != nil {
		if err := r.validate("worker escalations"); err != nil {
			return PendingReport{}, err
		}
	}
	return report, err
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
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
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
			ParkedHead:   esc.Metadata["lease_head"],
			RunID:        esc.Metadata["run_id"],
		}
		if !esc.CreatedAt.IsZero() {
			if age := now().Sub(esc.CreatedAt); age > 0 {
				row.AgeSeconds = int64(age / time.Second)
			}
		}
		if raw := esc.Metadata[executor.ParkEvidenceKey]; raw != "" {
			if evidence, err := executor.ParseParkEvidence(raw); err == nil {
				row.Placement = evidence.Placement
				row.RunID = evidence.RunID
			}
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
	if r.environmentProblems != nil {
		items, supported, err := r.environmentProblems.PendingEnvironmentProblems(ctx)
		if err != nil {
			return PendingReport{}, err
		}
		if supported {
			report.EnvironmentProblems = make([]PendingEnvironmentProblem, 0, len(items))
			report.EnvironmentProblems = append(report.EnvironmentProblems, items...)
		}
	}
	return report, nil
}
