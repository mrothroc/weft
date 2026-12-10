package sqlite

import (
	"testing"
	"time"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestQueueReapClockEncodingBoundary(t *testing.T) {
	for _, offset := range []time.Duration{100 * time.Millisecond, time.Second} {
		t.Run(offset.String(), func(t *testing.T) {
			s := newTestStore(t)
			task := seedReapTask(t, s, model.TaskStatusCompleted, queueStatusLeased)
			now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
			expiry := now.Add(offset)
			if _, err := s.DB().Exec(`UPDATE task_queue SET lease_expires_at=? WHERE task_id=?`, timefmt.Format(expiry), task); err != nil {
				t.Fatal(err)
			}
			l := NewSQLiteTaskLeaser(s.DB(), "worker", []string{"codex", "engine"})
			l.now = func() time.Time { return now }
			if err := l.reapRowsOutsideWorkStates(t.Context(), "", nil); err != nil {
				t.Fatal(err)
			}
			if queueStatusForTask(t, s, task) != queueStatusLeased {
				t.Fatal("canonical now prematurely reaped a live fractional grant")
			}
			now = expiry
			if err := l.reapRowsOutsideWorkStates(t.Context(), "", nil); err != nil {
				t.Fatal(err)
			}
			if queueStatusForTask(t, s, task) != queueStatusFailed {
				t.Fatal("shared clock exact expiry was not reaped")
			}
		})
	}
}
func TestQueueReapProductionClock(t *testing.T) {
	s := newTestStore(t)
	task := seedReapTask(t, s, model.TaskStatusCompleted, queueStatusLeased)
	l := NewSQLiteTaskLeaser(s.DB(), "worker", []string{"codex", "engine"})
	if err := l.reapRowsOutsideWorkStates(t.Context(), "", nil); err != nil {
		t.Fatal(err)
	}
	if queueStatusForTask(t, s, task) != queueStatusFailed {
		t.Fatal("production real clock did not reap genuinely expired legacy grant")
	}
}
