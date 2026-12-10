package plugin

import (
	"net"
	"testing"
)

// skipIfNoListener skips the test when a loopback TCP listener cannot be opened
// (e.g. sandboxed CI without network). Shared by the httptest-based transport
// and SSE tests. It previously lived alongside the registry tests, which have
// since moved to core/plugin; this is its dedicated home for the remaining
// in-package consumers.
func skipIfNoListener(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("network listener unavailable:", err)
	}
	_ = ln.Close()
}
