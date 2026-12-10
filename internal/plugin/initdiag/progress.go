// Package initdiag carries optional startup diagnostics on stderr, independently
// of the plugin wire protocol. Labels must describe operations, never arguments.
package initdiag

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

const Prefix = "WEFT_INIT_PROGRESS "

type Record struct {
	Version         int    `json:"version"`
	Sequence        uint64 `json:"sequence"`
	Phase           string `json:"phase"`
	Event           string `json:"event"`
	StartedUnixNano int64  `json:"started_unix_nano"`
	ElapsedNS       int64  `json:"elapsed_ns"`
}

// Trace writes small paired records. A nil trace is a silent observer.
type Trace struct {
	mu       sync.Mutex
	writer   io.Writer
	now      func() time.Time
	sequence uint64
}

func NewTrace(writer io.Writer, now func() time.Time) *Trace {
	if now == nil {
		now = time.Now
	}
	return &Trace{writer: writer, now: now}
}

func (t *Trace) emit(phase, event string, start time.Time, elapsed time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sequence++
	r := Record{Version: 1, Sequence: t.sequence, Phase: phase, Event: event, StartedUnixNano: start.UnixNano(), ElapsedNS: int64(elapsed)}
	b, err := json.Marshal(r)
	if err == nil && t.writer != nil {
		_, _ = fmt.Fprintf(t.writer, "%s%s\n", Prefix, b)
	}
}

// Begin emits before the operation. The returned completion uses monotonic time
// when the supplied clock has it. Enclosing durations are inclusive.
func (t *Trace) Begin(phase string) func() {
	if t == nil {
		return func() {}
	}
	start := t.now()
	t.emit(phase, "begin", start, 0)
	return func() { t.emit(phase, "end", start, t.now().Sub(start)) }
}
