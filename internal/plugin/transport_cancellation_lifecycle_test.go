package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestCancellationCooldownHandshake(t *testing.T) {
	binary := buildLifecyclePlugin(t, cancellationChild)
	ready := make(chan int, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		pid, err := strconv.Atoi(r.URL.Query().Get("pid"))
		if err != nil {
			pid = 0
		}
		ready <- pid
	}))
	defer server.Close()
	rt := NewRecoverableTransport(binary, RecoveryConfig{RequestTimeout: time.Minute})
	rt.SetEnv("WEFT_TEST_CANCEL_INIT_ACK", server.URL)
	rt.failed = true
	rt.failedAt = time.Now().Add(-rt.config.FailedCooldown)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := rt.Send(ctx, cancelRequest("echo")); result <- err }()
	var pid int
	select {
	case pid = <-ready:
	case err := <-result:
		t.Fatalf("startup returned before init barrier: %v", err)
	case <-time.After(cancellationWatchdog):
		t.Fatal("child did not receive init")
	}
	if pid <= 0 {
		t.Fatal("invalid child identity")
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Release() }()
	cancel()
	if err := awaitCancellation(t, result, func() { _ = process.Kill() }); !errors.Is(err, context.Canceled) {
		t.Errorf("cooldown handshake masked cancellation: %v", err)
	}
	if rt.CurrentTransport() != nil || rt.ActiveRequests() != 0 {
		t.Error("cancelled startup published a transport or leaked accounting")
	}
}

func TestCancellationRacesClose(t *testing.T) {
	binary := buildLifecyclePlugin(t, cancellationChild)
	for i := 0; i < 5; i++ {
		raw, rt, sender := cancellationFixture(t, binary, true)
		cancel, result := holdCancellationRequest(t, sender, "hold")
		start := make(chan struct{})
		closed := make(chan error, 1)
		go func() { <-start; closed <- raw.Close() }()
		go func() { <-start; cancel() }()
		close(start)
		err := awaitCancellation(t, result, func() { _ = raw.stdin.Close() })
		if !errors.Is(err, context.Canceled) && !isPluginCrash(err) {
			t.Errorf("concurrent close/cancel: %v", err)
		}
		select {
		case err := <-closed:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(cancellationWatchdog):
			t.Fatal("Close did not finish")
		}
		if raw.ActiveRequests() != 0 || rt.ActiveRequests() != 0 {
			t.Fatal("concurrent close/cancel leaked active request")
		}
	}
}
