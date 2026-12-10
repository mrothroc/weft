package runtimeregistry

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/redaction"
)

func TestRegistryGeneratedMetadataValidationBudget(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "aaaaaaaa")
	r, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entry := Entry{WorkerID: "budget-worker", PID: os.Getpid(), StartedAt: time.Now().UTC(), Exe: "engine", Mode: ModeForeground}
	if err := r.Write(entry); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(r.entryPath(entry.WorkerID))
	if err != nil {
		t.Fatal(err)
	}
	loss := executor.LeaseLoss{TaskID: strings.Repeat("a", 8<<20), ExecutionID: "budget-run", Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()}
	writes := 0
	r.ObserveWrite = func(string, []byte) { writes++ }
	runtime.GC()
	var pre, post runtime.MemStats
	runtime.ReadMemStats(&pre)
	err = r.RecordLeaseLoss(entry, loss, "confirmed")
	runtime.ReadMemStats(&post)
	var unsafe *redaction.UnsafeGeneratedOutputError
	if !errors.As(err, &unsafe) {
		t.Fatalf("missing typed collision refusal: %v", err)
	}
	if writes != 0 {
		t.Fatal("unsafe temp write crossed writer boundary")
	}
	after, readErr := os.ReadFile(r.entryPath(entry.WorkerID))
	if readErr != nil || !bytes.Equal(before, after) {
		t.Fatal("registry changed on refused metadata")
	}
	if _, err := os.Stat(r.entryPath(entry.WorkerID) + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file written")
	}
	allocated := post.TotalAlloc - pre.TotalAlloc
	t.Logf("metadata validation allocated %d bytes; heap before=%d after=%d", allocated, pre.HeapAlloc, post.HeapAlloc)
	// Total allocation bounds peak growth as well and cannot miss a short-lived peak.
	if allocated+uint64(len(loss.TaskID)) >= 64<<20 {
		t.Fatalf("generated validation exceeds 64 MiB allocation budget: %d", allocated)
	}
}
func TestRegistryIdentityMetadataBeforeTemp(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "worker-identity-collision")
	dir := t.TempDir() + "/absent"
	r, err := NewAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	err = r.Write(Entry{WorkerID: "worker-identity-collision-suffix", Mode: ModeHeadless})
	var unsafe *redaction.UnsafeGeneratedOutputError
	if !errors.As(err, &unsafe) {
		t.Fatalf("missing typed collision refusal: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("refusal followed first filesystem effect")
	}
}

func TestRegistryOriginalAndEncodedBeforeCreatingLock(t *testing.T) {
	for _, test := range []struct{ name, secret, id, cwd string }{
		{"escaped-original", "credential\"\ncanary", "safe-identity", "credential\"\ncanary"},
		{"encoded-only", `"worker_id": "x"`, "x", "safe-root"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("WEFT_API_TOKEN", test.secret)
			dir := t.TempDir() + "/absent"
			r, err := NewAt(dir)
			if err != nil {
				t.Fatal(err)
			}
			effects := 0
			r.ObserveWrite = func(string, []byte) { effects++ }
			err = r.Write(Entry{WorkerID: test.id, Cwd: test.cwd, Mode: ModeHeadless})
			var unsafe *redaction.UnsafeGeneratedOutputError
			if !errors.As(err, &unsafe) || effects != 0 {
				t.Fatal("original/encoded collision crossed write boundary")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("creating lock preceded metadata validation")
			}
		})
	}
}
