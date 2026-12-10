package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"wefthq.dev/weft/core/apperrors"
)

type absentCheckpointStore struct {
	*mockCheckpointStore
	err error
}

func (s *absentCheckpointStore) DeleteCheckpoint(context.Context, string) error { return s.err }
func TestDeleteCheckpointMeteredAbsenceOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, true}, {"absent", apperrors.ErrNotFound, true}, {"wrapped", fmt.Errorf("checkpoint missing: %w", apperrors.ErrNotFound), true},
		{"lost", errors.Join(apperrors.ErrNotFound, &LeaseLostError{}), false},
		{"refused", &TerminalReportError{Report: TerminalReportFail, Err: apperrors.ErrNotFound}, false},
		{"audit", &GateEvaluationRecoveryError{Err: apperrors.ErrNotFound}, false},
		{"workspace", &WorkspaceResultRecoveryError{Err: apperrors.ErrNotFound}, false},
		{"external_effect", &ExternalEffectRecoveryError{Err: apperrors.ErrNotFound}, false},
		{"artifact", &ArtifactRecoveryError{Err: apperrors.ErrNotFound}, false},
		{"progress", &ProgressReportError{Outcome: ProgressReportUnavailable, Err: apperrors.ErrNotFound}, false},
		{"permission", errors.Join(apperrors.ErrNotFound, errors.New("permission denied")), false},
		{"unavailable", errors.New("store unavailable"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)
			before := GlobalCheckpointMetrics.DeleteTotal.Load()
			got := DeleteCheckpointMetered(context.Background(), &absentCheckpointStore{mockCheckpointStore: newMockCheckpointStore(), err: tc.err}, "task")
			warned := strings.Contains(logs.String(), "level=WARN")
			if got != tc.want || warned == tc.want {
				t.Fatalf("checkpoint absence policy got=%v warning=%v want=%v logs=%s", got, warned, tc.want, logs.String())
			}
			wantDelta := int64(0)
			if tc.want {
				wantDelta = 1
			}
			if delta := GlobalCheckpointMetrics.DeleteTotal.Load() - before; delta != wantDelta {
				t.Fatalf("delete metric delta=%d want=%d", delta, wantDelta)
			}
		})
	}
}
