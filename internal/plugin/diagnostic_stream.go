package plugin

import (
	"fmt"
	"log/slog"
	"os"
	"wefthq.dev/weft/internal/worker/logsink"

	"wefthq.dev/weft/internal/redaction"
)

// Diagnostic lifecycle belongs to the transport; redaction knows only payloads.
type diagnosticStream struct {
	sanitizer *redaction.Stream
	callback  ProgressFunc
	requests  []string
}

// Only sanitizer output is allowed into the decorating delivery queue.
type sanitizedDiagnostic struct {
	text, request, source string
	callback              ProgressFunc
}

func (t *StdioTransport) diagnosticMatcherLocked() *secretValueRedactor {
	if t.inventoryProvider != nil {
		return t.inventoryProvider()
	}
	if t.stderrRedactor == nil {
		return newSecretValueRedactor(os.Environ())
	}
	return t.stderrRedactor
}

func (t *StdioTransport) newDiagnosticStreamLocked(cb ProgressFunc, physicalLines ...bool) *diagnosticStream {
	// This stream has one identifiable producer; A(E) is for shared unframed
	// descriptors only. Retain prefixes across records with the exact Stream.
	lineRecords := len(physicalLines) > 0 && physicalLines[0]
	return &diagnosticStream{sanitizer: redaction.NewStreamWithOptions(t.diagnosticMatcherLocked(), redaction.StreamOptions{Patterns: true, PolicyRecords: true, PolicyLines: lineRecords}), callback: cb}
}

func (t *StdioTransport) queueProgressLocked(s *diagnosticStream, records []string) {
	for _, text := range records {
		id := s.requests[0]
		s.requests = s.requests[1:]
		t.diagnosticQueue = append(t.diagnosticQueue, sanitizedDiagnostic{text: text, request: id, source: "progress", callback: s.callback})
	}
	// Do not retain the backing array or old IDs once all records have drained.
	if len(s.requests) == 0 {
		s.requests = nil
	}
}

// deliverProgress retains the existing callback/fallback choice, including late,
// unknown and uncorrelated frames, without inserting decoration into matcher input.
func (t *StdioTransport) deliverProgress(frame stdioFrame) {
	if frame.Message == "" {
		return
	}
	t.mu.Lock()
	cb := t.progressCallbacks[frame.RequestID]
	if t.privateDiagnostics {
		t.discardDiagnosticStreamsLocked()
		if cb != nil {
			t.diagnosticQueue = append(t.diagnosticQueue, sanitizedDiagnostic{callback: cb, source: "progress"})
		}
	} else {
		var s *diagnosticStream
		if _, active := t.pending[frame.RequestID]; active || cb != nil {
			if t.progressStreams == nil {
				t.progressStreams = map[string]*diagnosticStream{}
			}
			s = t.progressStreams[frame.RequestID]
			if s == nil {
				s = t.newDiagnosticStreamLocked(cb)
				t.progressStreams[frame.RequestID] = s
			}
		} else {
			if t.fallbackStream == nil {
				t.fallbackStream = t.newDiagnosticStreamLocked(nil)
			}
			s = t.fallbackStream
		}
		s.requests = append(s.requests, frame.RequestID)
		s.sanitizer.UpdateMatcher(t.diagnosticMatcherLocked())
		t.queueProgressLocked(s, s.sanitizer.Push(frame.Message))
	}
	t.mu.Unlock()
	t.drainDiagnostics()
}

func (t *StdioTransport) observeStderr(line string, _ *secretValueRedactor) {
	t.mu.Lock()
	if t.privateDiagnostics {
		t.discardDiagnosticStreamsLocked()
	} else {
		if t.stderrStream == nil {
			t.stderrStream = t.newDiagnosticStreamLocked(nil, true)
		}
		t.stderrStream.sanitizer.UpdateMatcher(t.diagnosticMatcherLocked())
		t.queueStderrLocked(t.stderrStream.sanitizer.Push(line))
	}
	t.mu.Unlock()
	t.drainDiagnostics()
}

func (t *StdioTransport) queueStderrLocked(records []string) {
	for _, text := range records {
		t.diagnosticQueue = append(t.diagnosticQueue, sanitizedDiagnostic{text: text, source: "stderr"})
	}
}

func (t *StdioTransport) finishProgressLocked(id string) {
	if s := t.progressStreams[id]; s != nil {
		if !t.privateDiagnostics {
			t.queueProgressLocked(s, s.sanitizer.Finish())
		}
		delete(t.progressStreams, id)
	}
}

func (t *StdioTransport) finishDiagnostics(progress, stderr bool) {
	t.mu.Lock()
	if t.privateDiagnostics {
		t.discardDiagnosticStreamsLocked()
	} else {
		if progress {
			for id := range t.progressStreams {
				t.finishProgressLocked(id)
			}
			if t.fallbackStream != nil {
				t.queueProgressLocked(t.fallbackStream, t.fallbackStream.sanitizer.Finish())
				t.fallbackStream = nil
			}
		}
		if stderr && t.stderrStream != nil {
			t.queueStderrLocked(t.stderrStream.sanitizer.Finish())
			t.stderrStream = nil
		}
	}
	t.mu.Unlock()
	t.drainDiagnostics()
}

func (t *StdioTransport) discardDiagnosticStreamsLocked() {
	t.progressStreams = nil
	t.fallbackStream = nil
	t.stderrStream = nil
}

// The queue preserves sanitization order while calling external callbacks without
// the transport mutex. Reentrant delivery appends work for the current drainer.
func (t *StdioTransport) drainDiagnostics() {
	t.mu.Lock()
	if t.diagnosticDraining {
		t.mu.Unlock()
		return
	}
	t.diagnosticDraining = true
	for len(t.diagnosticQueue) > 0 {
		d := t.diagnosticQueue[0]
		t.diagnosticQueue[0] = sanitizedDiagnostic{}
		t.diagnosticQueue = t.diagnosticQueue[1:]
		private := t.privateDiagnostics
		matcher := t.diagnosticMatcherLocked()
		name := matcher.Replace(t.pluginName)
		if !private && d.source == "stderr" {
			if t.initDiagnostics != nil {
				t.initDiagnostics.Observe(d.text)
			}
			t.appendStderrLocked(d.text)
		}
		t.mu.Unlock()
		if private {
			if d.callback != nil {
				d.callback(privateProgressNotice)
			}
		} else {
			t.decorateDiagnostic(d, name, matcher.Replace(d.request))
		}
		t.mu.Lock()
	}
	t.diagnosticQueue = nil
	t.diagnosticDraining = false
	t.mu.Unlock()
}

// Decoration consumes sanitized records; no raw payload enters fmt, slog, or callbacks.
func (t *StdioTransport) decorateDiagnostic(d sanitizedDiagnostic, name, request string) {
	if d.source == "stderr" {
		slog.Debug("plugin stderr", slog.String("plugin", name), slog.String("source", "stderr"), slog.String("line", d.text))
	} else if d.callback != nil {
		d.callback(d.text)
	} else {
		owned, err := logsink.OpenCapture("plugin", false)
		if err != nil {
			logsink.FailCapture()
			return
		}
		if owned != nil {
			_, _ = fmt.Fprintf(owned, "[plugin] %s (plugin=%q request=%q)\n", d.text, name, request)
			_ = owned.Close()
		} else {
			_, _ = fmt.Fprintf(os.Stderr, "[plugin] %s (plugin=%q request=%q)\n", d.text, name, request)
		}
	}
}
