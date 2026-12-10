package initdiag

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
)

const MaxRecordBytes = 4096
const MaxPhases = 64
const MaxDepth = 8

type phase struct {
	record    Record
	completed bool
	elapsed   time.Duration
}

// Collector is bounded independently of the stderr tail. Its owner serializes
// access; Snapshot does not wait for another record or a child process.
type Collector struct {
	start    time.Time
	now      func() time.Time
	phases   []phase
	stack    []int
	sequence uint64
	received time.Time
	dropped  int
}

type Snapshot struct {
	Phase, State, ElapsedSource, Timings       string
	ElapsedMS, ProgressAgeMS, ProcessElapsedMS float64
	Truncated                                  bool
	Dropped                                    int
}

func NewCollector(start time.Time, now func() time.Time) *Collector {
	if now == nil {
		now = time.Now
	}
	return &Collector{start: start, now: now}
}

func validLabel(s string) bool {
	if len(s) == 0 || len(s) > 96 {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func (c *Collector) Observe(line string) {
	if !strings.HasPrefix(line, Prefix) {
		return
	}
	var r Record
	if len(line) > MaxRecordBytes || json.Unmarshal([]byte(strings.TrimPrefix(line, Prefix)), &r) != nil || r.Version != 1 || r.Sequence <= c.sequence || !validLabel(r.Phase) || r.StartedUnixNano <= 0 || r.ElapsedNS < 0 || r.ElapsedNS > int64(24*time.Hour) {
		c.dropped++
		return
	}
	switch r.Event {
	case "begin":
		if len(c.phases) >= MaxPhases || len(c.stack) >= MaxDepth {
			c.dropped++
			return
		}
		c.phases = append(c.phases, phase{record: r})
		c.stack = append(c.stack, len(c.phases)-1)
	case "end":
		if len(c.stack) == 0 {
			c.dropped++
			return
		}
		i := c.stack[len(c.stack)-1]
		if c.phases[i].record.Phase != r.Phase || c.phases[i].record.StartedUnixNano != r.StartedUnixNano {
			c.dropped++
			return
		}
		c.phases[i].completed = true
		c.phases[i].elapsed = time.Duration(r.ElapsedNS)
		c.stack = c.stack[:len(c.stack)-1]
	default:
		c.dropped++
		return
	}
	c.sequence = r.Sequence
	c.received = c.now()
}

func activeElapsed(now time.Time, stamp int64) (float64, string) {
	d := now.Sub(time.Unix(0, stamp))
	if d < 0 || d > 24*time.Hour {
		return 0, "clock_anomaly"
	}
	return float64(d) / float64(time.Millisecond), "wall_clock_estimate"
}

func (c *Collector) Snapshot() Snapshot {
	now := c.now()
	s := Snapshot{Phase: "process_bootstrap", State: "no_plugin_marker_observed", ElapsedSource: "host_monotonic", ProcessElapsedMS: float64(now.Sub(c.start)) / float64(time.Millisecond), Truncated: c.dropped > 0, Dropped: c.dropped}
	s.ElapsedMS = s.ProcessElapsedMS
	if !c.received.IsZero() {
		s.ProgressAgeMS = float64(now.Sub(c.received)) / float64(time.Millisecond)
		s.Phase = "awaiting_init_response"
		s.State = "no_active_marker"
		s.ElapsedMS = s.ProgressAgeMS
	}
	if len(c.stack) > 0 {
		p := c.phases[c.stack[len(c.stack)-1]]
		s.Phase = p.record.Phase
		s.State = "running"
		s.ElapsedMS, s.ElapsedSource = activeElapsed(now, p.record.StartedUnixNano)
	}
	timings := make([]string, 0, len(c.phases))
	for _, p := range c.phases {
		if p.completed {
			timings = append(timings, fmt.Sprintf("%s:%.3fms", p.record.Phase, float64(p.elapsed)/float64(time.Millisecond)))
		} else {
			elapsed, source := activeElapsed(now, p.record.StartedUnixNano)
			timings = append(timings, fmt.Sprintf("%s:%.3fms-running-%s", p.record.Phase, elapsed, source))
		}
	}
	s.Timings = strings.Join(timings, ",")
	return s
}
