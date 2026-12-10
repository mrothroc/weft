package servertest

import (
	"encoding/json"
	"strconv"
	"sync"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

// StdioClient is the shared host-side request/response driver used by the
// daemon worker and scheduler test harnesses. Both exercise the same stdio
// transport round-trip against a pluginserver.Server, so the round-trip lives
// here once (the dupl linter flagged the per-harness copies).
type StdioClient struct {
	T      *testing.T
	Writer *transport.Writer
	Reader *transport.Reader
	// mu serializes the write-then-read round trip. The PRODUCTION stdio
	// transport multiplexes concurrent requests (per-request response channels),
	// so a worker loop legitimately calls it from its heartbeat goroutine while a
	// task goroutine is mid-call. This harness driver is a bare write+read pair, so
	// without the lock those two goroutines race on the writer/reader.
	// A pointer, because sessions embed the client by value and pass it around:
	// every copy shares one writer/reader pair, so it must share one lock.
	mu     *sync.Mutex
	reqSeq int
}

// NewStdioClient is the only supported way to build a StdioClient: it
// allocates the shared round-trip lock.
func NewStdioClient(t *testing.T, writer *transport.Writer, reader *transport.Reader) StdioClient {
	return StdioClient{T: t, Writer: writer, Reader: reader, mu: &sync.Mutex{}}
}

// Call sends a request on the "daemon" component and returns the decoded
// response, asserting the request/response IDs match.
func (c *StdioClient) Call(method string, params any) transport.Response {
	c.T.Helper()
	if c.mu == nil {
		c.T.Fatal("StdioClient built without NewStdioClient: no round-trip lock")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			c.T.Fatalf("marshal params for %s: %v", method, err)
		}
		raw = b
	}
	c.reqSeq++
	requestID := method + "-" + strconv.Itoa(c.reqSeq)
	if err := c.Writer.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: "daemon",
		Method:    method,
		Params:    raw,
		RequestID: requestID,
	}); err != nil {
		c.T.Fatalf("WriteFrame %s: %v", method, err)
	}
	frame, err := c.Reader.ReadFrame()
	if err != nil {
		c.T.Fatalf("ReadFrame %s: %v", method, err)
	}
	var resp transport.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		c.T.Fatalf("Unmarshal %s response: %v", method, err)
	}
	if resp.RequestID != requestID {
		c.T.Fatalf("%s RequestID = %q, want %q", method, resp.RequestID, requestID)
	}
	return resp
}
