package plugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

func TestCancellationBackstopBeforeAdmission(t *testing.T) {
	rt := NewRecoverableTransport("unused", RecoveryConfig{RequestTimeout: 25 * time.Millisecond})
	rt.mu.Lock()
	var once sync.Once
	release := func() { once.Do(rt.mu.Unlock) }
	defer release()
	result := make(chan error, 1)
	go func() { _, err := rt.Send(context.Background(), cancelRequest("echo")); result <- err }()
	err := awaitCancellation(t, result, release)
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != "TIMEOUT" {
		t.Errorf("backstop admission = %v, want TIMEOUT", err)
	}
	if rt.ActiveRequests() != 0 {
		t.Error("backstop admission leaked active count")
	}
}

func TestCancellationWriteAdmission(t *testing.T) {
	raw := NewStdioTransport("unused")
	raw.writeMu.Lock()
	var once sync.Once
	release := func() { once.Do(raw.writeMu.Unlock) }
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := raw.Send(ctx, cancelRequest("echo")); result <- err }()
	cancel()
	if err := awaitCancellation(t, result, release); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if raw.ActiveRequests() != 0 || len(raw.pending) != 0 {
		t.Error("write admission leaked accounting or waiter")
	}
}

func TestStdinDeadlineCapability(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	if _, err := probeStdinDeadline(writer); err != nil {
		t.Fatalf("platform pipe must be pollable: %v", err)
	}
	file, err := os.CreateTemp(t.TempDir(), "not-a-pipe")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	_, err = probeStdinDeadline(file)
	var capability *StdinDeadlineError
	if !errors.As(err, &capability) || !errors.Is(err, os.ErrNoDeadline) || capability.Operation != "probe" {
		t.Fatalf("nonpollable descriptor must fail with typed capability error: %v", err)
	}
	_, safe := sanitizePluginIngress(nil, nil, err)
	if !errors.As(safe, &capability) || !errors.Is(safe, os.ErrNoDeadline) {
		t.Errorf("typed capability outcome lost during ingress: %v", safe)
	}
}

func TestCancellationTornPipeBytes(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	raw := NewStdioTransport("unused")
	saturated := &saturatingStdin{File: writer, full: make(chan struct{})}
	raw.stdin = saturated
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := cancelRequest("echo")
	req.Params = append(append([]byte{'"'}, makePayload(2<<20)...), '"')
	result := make(chan error, 1)
	go func() { _, err := raw.Send(ctx, req); result <- err }()
	select {
	case <-saturated.full:
	case <-time.After(cancellationWatchdog):
		t.Fatal("audit pipe did not fill")
	}
	cancel()
	if err := awaitCancellation(t, result, func() { _ = writer.Close() }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	nextCtx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	if _, err := raw.Send(nextCtx, cancelRequest("next")); !isPluginCrash(err) {
		t.Errorf("torn instance accepted later call: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Error(err)
	}
	if err := reader.SetReadDeadline(time.Now().Add(cancellationWatchdog)); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 || bytes.ContainsRune(data, '\n') || int64(len(data)) != saturated.bytes.Load() {
		t.Errorf("torn frame was completed or interleaved: captured=%d written=%d", len(data), saturated.bytes.Load())
	}
}

func TestCancellationPreservesOtherActiveRequest(t *testing.T) {
	binary := buildLifecyclePlugin(t, cancellationChild)
	raw, rt, sender := cancellationFixture(t, binary, true)
	stop, held := holdCancellationRequest(t, sender, "hold")
	defer stop()
	rt.mu.Lock()
	var once sync.Once
	release := func() { once.Do(rt.mu.Unlock) }
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := make(chan error, 1)
	go func() { _, err := rt.Send(ctx, cancelRequest("queued")); result <- err }()
	err := awaitCancellation(t, result, release)
	if !errors.Is(err, context.Canceled) || rt.ActiveRequests() != 1 || raw.ActiveRequests() != 1 {
		t.Errorf("queued cancel affected active owner: error=%v wrapper=%d raw=%d", err, rt.ActiveRequests(), raw.ActiveRequests())
	}
	observer := &cancellationPingObserver{pluginSender: sender, counter: rt}
	hd := NewHeartbeatDispatcher(observer, "fixture", nil, HeartbeatConfig{Timeout: time.Second})
	hd.doPing()
	if observer.pings != 0 {
		t.Error("heartbeat failed to skip a genuine active owner")
	}
	release()
	stop()
	if err := awaitCancellation(t, held, func() { _ = raw.stdin.Close() }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertCancellationHeartbeat(t, raw, rt, sender, true)
}

func TestCancellationHeartbeatCooldownRecovery(t *testing.T) {
	binary := buildLifecyclePlugin(t, cancellationChild)
	raw, rt, sender := cancellationFixture(t, binary, true)
	raw.abortStdio("test stream retirement")
	observer := &cancellationPingObserver{pluginSender: sender, counter: rt}
	hd := NewHeartbeatDispatcher(observer, "fixture", NewIdleRestartPolicy(rt, "fixture", nil), HeartbeatConfig{MaxMisses: 1, Timeout: cancellationWatchdog})
	hd.doPing()
	if observer.pings != 1 || !rt.failed || rt.ActiveRequests() != 0 {
		t.Fatal("heartbeat did not observe and latch retired stream")
	}
	if rt.transport != nil {
		t.Fatal("failed latch restarted before cooldown")
	}
	rt.mu.Lock()
	rt.failedAt = time.Now().Add(-rt.config.FailedCooldown)
	rt.mu.Unlock()
	hd.doPing()
	fresh := rt.CurrentTransport()
	if observer.pings != 2 || fresh == nil || fresh == raw || rt.failed || hd.consecutiveMisses != 0 {
		t.Fatal("eligible heartbeat did not recover and reach fresh child")
	}
	t.Cleanup(func() { _ = rt.Close() })
}
