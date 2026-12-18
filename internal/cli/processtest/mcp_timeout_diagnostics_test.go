package processtest

import (
	"bytes"
	"io"
	"sync"
)

// mcpStderrCapture is a bounded, concurrency-safe stderr sink for a host
// process started by a precedenceMCP session. It keeps at most limit bytes and
// silently drops the rest, so a chatty or wedged host cannot grow test memory.
// Write always reports the full length so an io.MultiWriter sharing the
// destination with a caller-supplied writer never observes a short write.
type mcpStderrCapture struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func newMCPStderrCapture(limit int) *mcpStderrCapture {
	return &mcpStderrCapture{limit: limit}
}

func (c *mcpStderrCapture) Write(p []byte) (int, error) {
	written := len(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		c.buf.Write(p)
	}
	return written, nil
}

func (c *mcpStderrCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *mcpStderrCapture) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf.Reset()
}

// captureStderr installs a bounded capture on the session's host process before
// it starts, so a timeout can read the runtime's SIGQUIT goroutine dump. A
// caller-supplied writer (an stderr log file or buffer) keeps receiving its
// bytes through an io.MultiWriter.
func (s *precedenceMCP) captureStderr() *mcpStderrCapture {
	if s.stderr == nil {
		s.stderr = newMCPStderrCapture(1 << 20)
		if s.cmd.Stderr == nil {
			s.cmd.Stderr = s.stderr
		} else {
			s.cmd.Stderr = io.MultiWriter(s.cmd.Stderr, s.stderr)
		}
	}
	return s.stderr
}
