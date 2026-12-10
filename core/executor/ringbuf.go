package executor

import (
	"sync"
)

// RingBuffer is a thread-safe, fixed-size circular buffer that implements
// io.Writer. It stores the last N bytes written to it, automatically
// discarding older data when capacity is exceeded. This is used to capture
// executor output tails without unbounded memory growth.
type RingBuffer struct {
	mu   sync.Mutex
	buf  []byte
	size int
	pos  int  // next write position (wraps around)
	full bool // true once the buffer has wrapped at least once
}

// NewRingBuffer creates a new RingBuffer with the given capacity in bytes.
// If size <= 0, a default of 256KB is used.
func NewRingBuffer(size int) *RingBuffer {
	if size <= 0 {
		size = 256 * 1024
	}
	return &RingBuffer{
		buf:  make([]byte, size),
		size: size,
	}
}

// Write appends data to the ring buffer, overwriting the oldest data if
// the buffer is full. It always returns len(p), nil.
func (rb *RingBuffer) Write(p []byte) (n int, err error) {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	n = len(p)
	if n == 0 {
		return 0, nil
	}

	// If the write is larger than the buffer, only keep the tail.
	if n >= rb.size {
		copy(rb.buf, p[n-rb.size:])
		rb.pos = 0
		rb.full = true
		return n, nil
	}

	// Write may wrap around the end of the buffer.
	remaining := rb.size - rb.pos
	if n <= remaining {
		copy(rb.buf[rb.pos:], p)
		rb.pos += n
		if rb.pos == rb.size {
			rb.pos = 0
			rb.full = true
		}
	} else {
		// Split write: fill to end, then wrap to beginning.
		copy(rb.buf[rb.pos:], p[:remaining])
		copy(rb.buf, p[remaining:])
		rb.pos = n - remaining
		rb.full = true
	}

	return n, nil
}

// Bytes returns a copy of the buffer's current contents in chronological
// order (oldest bytes first). The returned slice is safe to modify.
func (rb *RingBuffer) Bytes() []byte {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	if !rb.full {
		out := make([]byte, rb.pos)
		copy(out, rb.buf[:rb.pos])
		return out
	}

	// Buffer has wrapped: data from pos..end is oldest, 0..pos is newest.
	out := make([]byte, rb.size)
	copy(out, rb.buf[rb.pos:])
	copy(out[rb.size-rb.pos:], rb.buf[:rb.pos])
	return out
}

// Tail returns the last n bytes of the buffer's contents. If the buffer
// contains fewer than n bytes, all contents are returned.
//
// Implementation note: Tail calls Bytes() which copies the entire buffer.
// This is acceptable because Tail is only called once per progress flush
// (~30s intervals), the buffer is bounded (default 256KB), and the full
// copy ensures a consistent snapshot under concurrent writes.
func (rb *RingBuffer) Tail(n int) []byte {
	all := rb.Bytes()
	if n >= len(all) {
		return all
	}
	return all[len(all)-n:]
}

// Len returns the number of bytes currently stored in the buffer.
func (rb *RingBuffer) Len() int {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	if rb.full {
		return rb.size
	}
	return rb.pos
}

// Reset clears the buffer.
func (rb *RingBuffer) Reset() {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	rb.pos = 0
	rb.full = false
}
