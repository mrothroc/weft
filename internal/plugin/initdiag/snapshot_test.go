package initdiag

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func observe(t *testing.T, c *Collector, seq uint64, name, event string, start time.Time, d time.Duration) {
	t.Helper()
	b, err := json.Marshal(Record{1, seq, name, event, start.UnixNano(), int64(d)})
	if err != nil {
		t.Fatal(err)
	}
	c.Observe(Prefix + string(b))
}

func TestInitDiagnosticTiming(t *testing.T) {
	start := time.Unix(100, 0)
	now := start
	c := NewCollector(start, func() time.Time { return now })
	observe(t, c, 1, "outer", "begin", start, 0)
	observe(t, c, 2, "configuration", "begin", start, 0)
	now = now.Add(5 * time.Millisecond)
	observe(t, c, 3, "configuration", "end", start, 5*time.Millisecond)
	observe(t, c, 4, "slow_init", "begin", now, 0)
	now = now.Add(10 * time.Millisecond)
	s := c.Snapshot()
	if s.Phase != "slow_init" {
		t.Fatalf("running phase got %s want slow_init", s.Phase)
	}
	if s.ElapsedMS != 10 {
		t.Fatalf("active phase elapsed missing: %+v", s)
	}
	if !strings.Contains(s.Timings, "configuration:5.000ms") {
		t.Fatalf("completed phase duration mismatch: %+v", s)
	}
	if s.ProgressAgeMS != 10 || s.ProcessElapsedMS != 15 || s.ElapsedSource != "wall_clock_estimate" {
		t.Fatalf("timing sources mismatch: %+v", s)
	}
	now = start.Add(-time.Second)
	if c.Snapshot().ElapsedSource != "clock_anomaly" {
		t.Fatal("clock anomaly missing")
	}
	if _, source := activeElapsed(start, math.MaxInt64); source != "clock_anomaly" {
		t.Fatal("overflow timestamp accepted")
	}
}

func TestInitDiagnosticBounds(t *testing.T) {
	now := time.Unix(100, 0)
	t.Run("validation", func(t *testing.T) {
		c := NewCollector(now, nil)
		observe(t, c, 1, "valid", "begin", now, 0)
		for _, line := range []string{Prefix + "{", Prefix + strings.Repeat("x", MaxRecordBytes), Prefix + `{"version":2,"sequence":2,"phase":"bad","event":"begin","started_unix_nano":100}`, Prefix + `{"version":1,"sequence":2,"phase":"bad space","event":"begin","started_unix_nano":100}`} {
			c.Observe(line)
		}
		observe(t, c, 2, strings.Repeat("x", 97), "begin", now, 0)
		observe(t, c, 2, "negative", "begin", now, -1)
		observe(t, c, 2, "unmatched", "end", now, 0)
		observe(t, c, 1, "badsequence", "begin", now, 0)
		if c.Snapshot().Phase != "valid" || c.dropped != 8 {
			t.Fatalf("invalid marker changed active phase: %+v dropped=%d", c.Snapshot(), c.dropped)
		}
	})
	t.Run("history", func(t *testing.T) {
		c := NewCollector(now, nil)
		for i := 0; i < MaxPhases+2; i++ {
			observe(t, c, uint64(2*i+1), "phase", "begin", now, 0)
			observe(t, c, uint64(2*i+2), "phase", "end", now, time.Millisecond)
		}
		if len(c.phases) > MaxPhases || !c.Snapshot().Truncated {
			t.Fatalf("diagnostic history exceeded bound: %d truncated=%v", len(c.phases), c.Snapshot().Truncated)
		}
	})
	t.Run("depth", func(t *testing.T) {
		c := NewCollector(now, nil)
		for i := 0; i < MaxDepth+1; i++ {
			observe(t, c, uint64(i+1), "phase", "begin", now, 0)
		}
		if len(c.stack) > MaxDepth || !c.Snapshot().Truncated {
			t.Fatal("diagnostic depth exceeded bound")
		}
	})
}
