package execproc

import (
	"bytes"
	"io"
	"sync/atomic"
)

// Capture retains a bounded stream prefix and observes copy completion.
// It owns no command, cancellation, signal, process group or wait policy.
// Construct a fresh Capture for each stream. Read String and Truncated only
// after the copy has joined; Complete can also be read while copying.
type Capture struct {
	buffer   captureWriter
	sink     io.Writer
	complete atomic.Bool
}

// NewCapture uses the same prefix limit and tee ordering as Run.
// A zero limit is unbounded. The tee receives the complete stream, including
// bytes discarded from the retained prefix.
func NewCapture(maxBytes int64, tee io.Writer) *Capture {
	c := &Capture{buffer: captureWriter{max: maxBytes}}
	c.sink = &c.buffer
	if tee != nil {
		c.sink = io.MultiWriter(&c.buffer, tee)
	}
	return c
}

func (c *Capture) writer() io.Writer {
	if c.sink != nil {
		return c.sink
	}
	return &c.buffer
}

// Write preserves capture and tee results but cannot establish EOF.
func (c *Capture) Write(p []byte) (int, error) {
	c.complete.Store(false)
	return c.writer().Write(p)
}

// ReadFrom records completion only after actual EOF and successful delivery.
// Narrow interfaces keep optimized copy methods from bypassing the witness.
func (c *Capture) ReadFrom(source io.Reader) (int64, error) {
	c.complete.Store(false)
	witness := &captureEOFReader{source: source}
	n, err := io.Copy(captureWriteOnly{c.writer()}, witness)
	if err == nil && witness.eof {
		c.complete.Store(true)
	}
	return n, err
}

func (c *Capture) String() string  { return c.buffer.String() }
func (c *Capture) Truncated() bool { return c.buffer.Truncated() }

// Complete is positive stream EOF evidence, independent of byte truncation.
// Its zero value is false; neither a manual Write nor a process exit proves EOF.
func (c *Capture) Complete() bool { return c != nil && c.complete.Load() }

type captureWriteOnly struct{ io.Writer }

type captureEOFReader struct {
	source io.Reader
	eof    bool
}

func (r *captureEOFReader) Read(p []byte) (int, error) {
	n, err := r.source.Read(p)
	if err == io.EOF {
		r.eof = true
	}
	return n, err
}

type captureWriter struct {
	buf       bytes.Buffer
	max       int64
	seen      int64
	truncated bool
}

func newCaptureWriter(max int64) *captureWriter {
	return &captureWriter{max: max}
}

func (w *captureWriter) Write(p []byte) (int, error) {
	if w.max == 0 {
		_, _ = w.buf.Write(p)
		w.seen += int64(len(p))
		return len(p), nil
	}

	if w.seen < w.max {
		remaining := w.max - w.seen
		keep := int64(len(p))
		if keep > remaining {
			keep = remaining
		}
		if keep > 0 {
			_, _ = w.buf.Write(p[:keep])
		}
	}

	w.seen += int64(len(p))
	if w.seen > w.max {
		w.truncated = true
	}
	return len(p), nil
}

func (w *captureWriter) String() string {
	return w.buf.String()
}

func (w *captureWriter) Truncated() bool {
	return w.truncated
}
