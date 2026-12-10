package plugin

import (
	"errors"
	"net"
	"testing"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
)

// A reason frame ends the permit whatever happens, but its reason is the only
// diagnostic the client gets. It must survive a reader that arrives after the
// lease's remaining time is spent: the frame for an expired lease is written
// with no remaining time at all.
func TestLeaseRootReasonFrameSurvivesASpentDeadline(t *testing.T) {
	r, b, value, root, a, _ := rootTestRegistration(t)
	a.mu.Lock()
	a.deadline = time.Now().Add(-time.Second)
	a.mu.Unlock()
	nonce, err := coreplugin.LeaseRootRandom()
	if err != nil {
		t.Fatal(err)
	}
	params, err := coreplugin.EncodeLeaseRootMessage(b.Secret, "request", coreplugin.LeaseRootQuery{Context: value, Root: root, Nonce: nonce})
	if err != nil {
		t.Fatal(err)
	}
	// net.Pipe writes block until the peer reads, so the server's write
	// deadline is measured against this reader's delay.
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go func() {
		r.serve(server)
		_ = server.Close()
	}()
	if err := transport.NewWriter(client).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "workspace_root", Method: "verify", RequestID: nonce, Params: params}); err != nil {
		t.Fatal(err)
	}
	// A late reader: well past the spent remaining time, well inside a bounded window.
	time.Sleep(50 * time.Millisecond)
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	raw, err := transport.NewReader(client, transport.WithBuffer(coreplugin.LeaseRootFrameLimit)).ReadFrame()
	if err != nil {
		t.Fatalf("reason frame lost to the write deadline: %v", err)
	}
	var response transport.Response
	if err := jsonstrict.Decode(raw, &response); err != nil {
		t.Fatal(err)
	}
	var frame coreplugin.LeaseRootPermitFrame
	if err := coreplugin.DecodeLeaseRootMessage(response.Result, b.Secret, "response", &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Reason != coreplugin.ErrLeaseRootExpired.Error() {
		t.Fatalf("reason = %q, want %q", frame.Reason, coreplugin.ErrLeaseRootExpired)
	}
}

// A known reason frame reaches the client as the package sentinel, so callers
// can branch with errors.Is instead of comparing text.
func TestLeaseRootRecheckReasonsAreSentinels(t *testing.T) {
	for fault, want := range map[string]error{"expiry": coreplugin.ErrLeaseRootExpired, "loss": coreplugin.ErrLeaseRootRevoked} {
		t.Run(fault, func(t *testing.T) {
			_, b, value, root, a, _ := rootTestRegistration(t)
			permit, err := b.Verify(t.Context(), value, root)
			if err != nil {
				t.Fatal(err)
			}
			defer permit.Close()
			if fault == "expiry" {
				a.mu.Lock()
				a.deadline = time.Now().Add(-time.Second)
				a.mu.Unlock()
			} else {
				a.revoke()
			}
			if err := permit.Recheck(t.Context()); !errors.Is(err, want) {
				t.Fatalf("Recheck error = %v, want errors.Is %v", err, want)
			}
		})
	}
}
