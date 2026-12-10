//go:build unix

package dispatchdeadlinefixture

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func controlPair(t *testing.T, peer <-chan struct{}) (*Control, *Control) {
	t.Helper()
	dir := t.TempDir()
	if err := CreateControl(dir); err != nil {
		t.Fatal(err)
	}
	client, err := OpenControl(dir, false, peer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	server, err := OpenControl(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	return client, server
}

func TestDispatchDeadlineControl(t *testing.T) {
	t.Run("large_payload_round_trip", func(t *testing.T) {
		client, server := controlPair(t, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		body := strings.Repeat("fixture", 1000)
		go func() {
			done <- ServeControl(ctx, server, func(context.Context, Message) (any, error) { return body, nil })
		}()
		var got string
		if err := client.Call(ctx, "stop", "", &got); err != nil {
			t.Fatal(err)
		}
		if got != body {
			t.Fatalf("payload mismatch: %d", len(got))
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
	t.Run("peer_dies_before_ready", func(t *testing.T) {
		peer := make(chan struct{})
		close(peer)
		client, _ := controlPair(t, peer)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := client.Call(ctx, "ready", "", nil); err == nil || !strings.Contains(err.Error(), "peer exited") {
			t.Fatalf("peer death: %v", err)
		}
	})
	t.Run("lost_acknowledgment", func(t *testing.T) {
		peer := make(chan struct{})
		client, server := controlPair(t, peer)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := server.Receive(ctx)
			if err == nil {
				close(peer)
			}
			done <- err
		}()
		if err := client.Call(ctx, "ready", "", nil); err == nil || !strings.Contains(err.Error(), "peer exited") {
			t.Fatalf("lost ack: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
	t.Run("canceled_full_fifo", func(t *testing.T) {
		client, _ := controlPair(t, nil)
		for {
			_, err := unix.Write(client.out, make([]byte, controlLimit))
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := client.Send(ctx, Message{Op: "ready"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked write cancellation: %v", err)
		}
	})
	t.Run("canceled_receive", func(t *testing.T) {
		client, _ := controlPair(t, nil)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := client.Receive(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("read cancellation: %v", err)
		}
	})
	t.Run("canceled_queued_call", func(t *testing.T) {
		client, _ := controlPair(t, nil)
		client.callLock <- struct{}{}
		defer func() { <-client.callLock }()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := client.Call(ctx, "stop", "", nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("queued cleanup call ignored cancellation: %v", err)
		}
	})
	t.Run("sequence_mismatch", func(t *testing.T) {
		client, server := controlPair(t, nil)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			request, err := server.Receive(ctx)
			if err == nil {
				body, _ := json.Marshal("wrong")
				err = server.Send(ctx, Message{Seq: request.Seq + 1, Body: body})
			}
			done <- err
		}()
		if err := client.Call(ctx, "ready", "", nil); err == nil || !strings.Contains(err.Error(), "sequence") {
			t.Fatalf("sequence mismatch: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}
