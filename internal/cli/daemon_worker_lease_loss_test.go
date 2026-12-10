package cli

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

func TestWorkerLossPublicationLogsFailureCause(t *testing.T) {
	registry, err := runtimeregistry.NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity := runtimeregistry.Entry{WorkerID: "worker", PID: 123, StartedAt: time.Now().UTC(), Exe: "engine", Mode: runtimeregistry.ModeForeground}
	if err := registry.Write(identity); err != nil {
		t.Fatal(err)
	}
	identity.PID++
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	defer slog.SetDefault(previous)
	publishWorkerLeaseLoss(registry, identity, executor.LeaseLoss{ExecutionID: "run", Lease: executor.LeaseRef{Token: "private-bearer"}}, "confirmed")
	if !strings.Contains(output.String(), "runtime worker identity changed") {
		t.Fatalf("publication diagnostic omitted cause: %s", output.String())
	}
	if strings.Contains(output.String(), "private-bearer") {
		t.Fatal("publication diagnostic leaked token")
	}
}

func TestWorkerLossObserverCleanupIdempotent(t *testing.T) {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { <-stop; close(done) }()
	cleanup := workerLossObserverCleanup(stop, done, "worker")
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("worker loss observer cleanup panicked on repeat: %v", p)
		}
	}()
	cleanup()
	cleanup()
	var calls sync.WaitGroup
	for i := 0; i < 8; i++ {
		calls.Add(1)
		go func() { defer calls.Done(); cleanup() }()
	}
	calls.Wait()
}
