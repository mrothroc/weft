//go:build darwin

package dispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

func TestDetachedFailedSnapshot(t *testing.T) {
	calls := 0
	first := time.Unix(100, 0)
	scan := func(_ context.Context, after time.Time) ([]procidentity.DetachedProcess, error) {
		calls++
		if !after.Equal(first) {
			t.Errorf("after %v", after)
		}
		return nil, errors.New("snapshot unavailable")
	}
	entries := []execproc.ProcessEvidence{{NotStarted: true}}
	if w := detachedProcessWarning(entries, scan); w != nil || calls != 0 {
		t.Fatal("checked no-start")
	}
	for _, at := range []time.Time{first.Add(time.Minute), first} {
		entries = append(entries, execproc.ProcessEvidence{Leader: execproc.ProcessIdentity{Birth: timefmt.Format(at)}})
	}
	w := detachedProcessWarning(entries, scan)
	if calls != 1 || w == nil || w.Message != "Detached process check could not run." || len(w.Processes) != 0 {
		t.Fatalf("calls=%d warning=%+v", calls, w)
	}
}
