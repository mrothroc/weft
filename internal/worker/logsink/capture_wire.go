package logsink

// Capture protocol is private to the worker and its same-binary collector.
import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"

	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/redaction"
)

const CapturePayloadLimit = 32 << 10
const CaptureFrameLimit = 64 << 10
const CaptureStreamLimit = 32

type CaptureFrame struct {
	Version  int      `json:"version"`
	Op       string   `json:"op"`
	ID       uint64   `json:"id"`
	Sequence uint64   `json:"sequence"`
	Source   string   `json:"source,omitempty"`
	Shared   *bool    `json:"shared,omitempty"`
	Data     []byte   `json:"data,omitempty"`
	Secrets  [][]byte `json:"secrets,omitempty"`
}
type CaptureAck struct {
	Reason   string `json:"reason,omitempty"`
	Sequence uint64 `json:"sequence"`
	Status   string `json:"status"`
}

func CaptureSource(source string) bool {
	switch source {
	case "stdout", "stderr", "slog", "engine.stdout", "engine.stderr", "plugin", "crash", "diagnostic":
		return true
	}
	return false
}

type CaptureClient struct {
	mu             sync.Mutex
	controlMu      sync.Mutex
	ackMu          sync.Mutex
	ioMu           sync.Mutex
	inFlight       sync.WaitGroup
	wire           *wire.Writer
	data           io.WriteCloser
	ack            *wire.Reader
	pending        map[uint64]chan CaptureAck
	failed         chan struct{}
	failOnce       sync.Once
	ackFile        io.Closer
	sequence, next uint64
	stopped        atomic.Bool
	managedFailed  atomic.Bool
}

func NewCaptureClient(data io.WriteCloser, ack io.ReadCloser) *CaptureClient {
	c := &CaptureClient{wire: NewCaptureFrameWriter(data), data: data, ack: wire.NewReader(ack, wire.WithBuffer(CaptureFrameLimit)), ackFile: ack, pending: make(map[uint64]chan CaptureAck), failed: make(chan struct{})}
	go func() {
		for {
			raw, err := c.ack.ReadFrame()
			var reply CaptureAck
			if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Status == "CAPTURE_FAILED" {
				if reply.Status == "CAPTURE_FAILED" {
					c.managedFailed.Store(true)
				}
				c.failOnce.Do(func() { close(c.failed) })
				return
			}
			if reply.Status == "SHUTDOWN_ACCEPTED" || reply.Status == "SHUTDOWN_DONE" {
				continue
			}
			c.ackMu.Lock()
			ch := c.pending[reply.Sequence]
			c.ackMu.Unlock()
			if ch == nil {
				c.failOnce.Do(func() { close(c.failed) })
				return
			}
			select {
			case ch <- reply:
			case <-c.failed:
				return
			}

		}
	}()
	return c
}

// Only the physical full-frame write owns mu. ACK waiting holds no data lock.
func (c *CaptureClient) sendFrame(frame CaptureFrame, ack bool) error {
	c.mu.Lock()
	if c.stopped.Load() {
		c.mu.Unlock()
		return os.ErrClosed
	}
	c.sequence++
	frame.Sequence = c.sequence
	frame.Version = 2
	var replyCh chan CaptureAck
	if ack {
		replyCh = make(chan CaptureAck, 1)
		c.ackMu.Lock()
		c.pending[frame.Sequence] = replyCh
		c.ackMu.Unlock()
	}
	err := c.wire.WriteFrame(frame)
	c.mu.Unlock()
	if ack {
		defer func() { c.ackMu.Lock(); delete(c.pending, frame.Sequence); c.ackMu.Unlock() }()
	}
	if err != nil {
		return err
	}
	if ack {
		var reply CaptureAck
		select {
		case reply = <-replyCh:
		case <-c.failed:
			return errors.New("capture registration refused")
		}
		if reply.Sequence == frame.Sequence && reply.Status == "REFUSED_ADMISSION" {
			switch reply.Reason {
			case "too_short", "too_large", "reserved", "inventory_limit", "generated_identity":
				return &redaction.UnsafeSecretError{Reason: reply.Reason}
			}
			return errors.New("capture admission reply invalid")
		}
		if reply.Status == "REFUSED_CAPACITY" {
			return &CaptureCapacityError{}
		}
		if reply.Sequence != frame.Sequence || reply.Status != "OK" {
			return errors.New("capture registration refused")
		}
	}
	return nil
}
func (c *CaptureClient) Register(secrets []string) error {
	if !c.begin() {
		return os.ErrClosed
	}
	defer c.inFlight.Done()
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	for len(secrets) > 0 {
		var batch [][]byte
		size := 0
		for len(secrets) > 0 && size+len(secrets[0]) <= CapturePayloadLimit {
			batch = append(batch, []byte(secrets[0]))
			size += len(secrets[0])
			secrets = secrets[1:]
		}
		if len(batch) == 0 {
			return errors.New("capture secret exceeds frame cap")
		}
		if err := c.sendFrame(CaptureFrame{Op: "ADD_SECRET", Secrets: batch}, true); err != nil {
			return err
		}
	}
	return nil
}

// Open protects an unclassified byte stream as shared. Use OpenOwned only
// when a dedicated producer owns the stream or an upstream sanitizer owns it.
func (c *CaptureClient) Open(source string) (*CaptureWriter, error) {
	return c.open(source, nil)
}

func (c *CaptureClient) OpenOwned(source string) (*CaptureWriter, error) {
	shared := false
	return c.open(source, &shared)
}

func (c *CaptureClient) open(source string, shared *bool) (*CaptureWriter, error) {
	if !c.begin() {
		return nil, os.ErrClosed
	}
	defer c.inFlight.Done()
	if !CaptureSource(source) {
		return nil, errors.New("invalid capture source")
	}
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	c.next++
	if err := c.sendFrame(CaptureFrame{Op: "OPEN", ID: c.next, Source: source, Shared: shared}, true); err != nil {
		return nil, err
	}
	return &CaptureWriter{client: c, id: c.next}, nil
}

// Disconnect never acquires the frame mutex: it releases a writer frozen in a
// partial frame and the corresponding admission waiter independently.
func (c *CaptureClient) StopWrites() error {
	c.ioMu.Lock()
	c.stopped.Store(true)
	c.ioMu.Unlock()
	return c.data.Close()
}
func (c *CaptureClient) Disconnect() error { return errors.Join(c.StopWrites(), c.ackFile.Close()) }

type CaptureWriter struct {
	mu     sync.Mutex
	client *CaptureClient
	id     uint64
	closed atomic.Bool
}

func (w *CaptureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.client.begin() {
		return 0, os.ErrClosed
	}
	defer w.client.inFlight.Done()
	if w.closed.Load() {
		return 0, os.ErrClosed
	}
	written := 0
	for len(p) > 0 {
		n := min(len(p), CapturePayloadLimit)
		err := w.client.sendFrame(CaptureFrame{Op: "DATA", ID: w.id, Data: p[:n]}, false)
		if err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}
func (w *CaptureWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.client.begin() {
		return os.ErrClosed
	}
	defer w.client.inFlight.Done()
	if w.closed.Swap(true) {
		return nil
	}
	return w.client.sendFrame(CaptureFrame{Op: "CLOSE", ID: w.id}, false)
}

var activeCapture atomic.Pointer[CaptureClient]

func InstallCapture(c *CaptureClient) func() {
	activeCapture.Store(c)
	return func() { activeCapture.CompareAndSwap(c, nil) }
}
func OpenOwnedCapture(source string) (*CaptureWriter, error) {
	return OpenCapture(source, false)
}

// OpenCapture preserves the plugin diagnostic adapter's explicit ownership
// selection. An owned opening always declares its classification on the wire.
func OpenCapture(source string, shared bool) (*CaptureWriter, error) {
	c := activeCapture.Load()
	if c == nil {
		return nil, nil
	}
	if shared {
		return c.Open(source)
	}
	return c.OpenOwned(source)
}

// Route retains a ring/capture tee while replacing only its OS output at Run.
type CaptureRoute struct{ Local, Output io.Writer }

func (r CaptureRoute) Write(p []byte) (int, error) { return io.MultiWriter(r.Local, r.Output).Write(p) }
func ResolveCaptureOutput(w io.Writer, source string) (io.Writer, func() error, error) {
	var local io.Writer
	if r, ok := w.(CaptureRoute); ok {
		local = r.Local
		w = r.Output
	}
	if f, ok := w.(*os.File); !ok || (f != os.Stdout && f != os.Stderr) {
		if local != nil {
			return io.MultiWriter(local, w), func() error { return nil }, nil
		}
		return w, func() error { return nil }, nil
	}
	capture := activeCapture.Load()
	if capture == nil {
		if local != nil {
			return io.MultiWriter(local, w), func() error { return nil }, nil
		}
		return w, func() error { return nil }, nil
	}
	owned, err := capture.Open(source)
	if err != nil {
		return nil, nil, err
	}
	var out io.Writer = owned
	if local != nil {
		out = io.MultiWriter(local, owned)
	}
	return out, owned.Close, nil
}

func (c *CaptureClient) Failed() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.failed
}

type CaptureCapacityError struct{}

func (*CaptureCapacityError) Error() string {
	return "capture state capacity exceeded; reduce concurrent capture sources"
}
func (*CaptureCapacityError) ErrorKind() string { return "capture_capacity" }

// Core framing emits one write; this wrapper supplies full-write semantics.
type captureFullWriter struct{ io.Writer }

func (w captureFullWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n, err := w.Writer.Write(p)
		if n < 0 || n > len(p) {
			return total, io.ErrShortWrite
		}
		total += n
		p = p[n:]
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}
func NewCaptureFrameWriter(w io.Writer) *wire.Writer { return wire.NewWriter(captureFullWriter{w}) }

func (c *CaptureClient) begin() bool {
	c.ioMu.Lock()
	defer c.ioMu.Unlock()
	if c.stopped.Load() {
		return false
	}
	c.inFlight.Add(1)
	return true
}
func (c *CaptureClient) Join() { c.inFlight.Wait() }

func (c *CaptureClient) ManagedFailure() bool { return c != nil && c.managedFailed.Load() }

func CaptureActive() bool { return activeCapture.Load() != nil }

// FailCapture reports a bounded-state refusal as capture failure. A producer must
// never merge its refused owned source back into a raw shared descriptor.
func FailCapture() {
	if c := activeCapture.Load(); c != nil {
		_ = c.sendFrame(CaptureFrame{Op: "FAIL"}, false)
		c.managedFailed.Store(true)
		c.failOnce.Do(func() { close(c.failed) })
	}
}
