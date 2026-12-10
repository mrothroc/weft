package initdiag

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestInitProgressWriterFailure(t *testing.T) {
	end := NewTrace(failingWriter{}, nil).Begin("configuration")
	end()
	var quiet *Trace
	quiet.Begin("quiet")()
}

func TestInitProgressPairedPhases(t *testing.T) {
	now := time.Unix(100, 0)
	var out bytes.Buffer
	trace := NewTrace(&out, func() time.Time { return now })
	parent := trace.Begin("outer")
	child := trace.Begin("inner")
	now = now.Add(5 * time.Millisecond)
	child()
	now = now.Add(5 * time.Millisecond)
	parent()
	c := NewCollector(now.Add(-20*time.Millisecond), func() time.Time { return now })
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		c.Observe(line)
	}
	s := c.Snapshot()
	if s.Truncated || s.State != "no_active_marker" || !strings.Contains(s.Timings, "inner:5.000ms") || !strings.Contains(s.Timings, "outer:10.000ms") {
		t.Fatalf("paired inclusive phase durations mismatch: %+v", s)
	}
}
