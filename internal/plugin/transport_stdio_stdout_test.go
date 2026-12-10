package plugin

import (
	"errors"
	"os"
	"testing"
	"time"
)

// Reaping before StartReadLoop must preserve every buffered response, not just
// the handshake line, and the reader must release its descriptor after EOF.
func TestLifecycle_StdoutDrainAfterExit(t *testing.T) {
	binary := buildLifecyclePlugin(t, `package main

import "fmt"

func main() {
	fmt.Println(`+"`"+`{"type":"response","request_id":"first","result":{"ok":true}}`+"`"+`)
	fmt.Println(`+"`"+`{"type":"response","request_id":"last","result":{"ok":true}}`+"`"+`)
}
`)
	transport := startLifecycleTransport(t, binary, "stdout-drain-after-exit")
	select {
	case <-transport.waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for plugin process to be reaped")
	}
	if transport.waitErr != nil {
		t.Fatalf("plugin exit: %v", transport.waitErr)
	}

	responses := map[string]chan *Response{
		"first": make(chan *Response, 1),
		"last":  make(chan *Response, 1),
	}
	for id, ch := range responses {
		transport.pending[id] = ch
	}
	transport.StartReadLoop()
	select {
	case <-transport.stdoutDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for stdout drain")
	}
	for id, ch := range responses {
		select {
		case resp := <-ch:
			if resp.Error != nil || resp.RequestID != id || string(resp.Result) != `{"ok":true}` {
				t.Errorf("response %q = %+v, want successful buffered response", id, resp)
			}
		default:
			t.Errorf("missing buffered response %q", id)
		}
	}
	assertStdoutClosed(t, transport)
}

func assertStdoutClosed(t *testing.T, transport *StdioTransport) {
	t.Helper()
	if transport.stdout == nil {
		t.Fatal("stdout = nil, want host-owned reader")
	}
	// GracefulShutdown's Kill branch closes the reader asynchronously after
	// waitDone, so closure is eventual. Bound the wait by the shutdown and
	// termination grace budget plus a scheduling margin.
	waitForLifecycleCondition(t, shutdownTimeout+terminateGracePeriod+5*time.Second, func() bool {
		_, err := transport.stdout.Stat()
		return errors.Is(err, os.ErrClosed)
	})
}
