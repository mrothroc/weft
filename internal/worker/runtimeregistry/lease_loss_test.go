package runtimeregistry

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestLeaseLossPublicationIsSanitizedAndIdentityChecked(t *testing.T) {
	r, _ := NewAt(t.TempDir())
	entry := Entry{WorkerID: "worker", PID: 123, StartedAt: time.Now().UTC(), Exe: "engine", Mode: ModeForeground}
	if err := r.Write(entry); err != nil {
		t.Fatal(err)
	}
	loss := executor.LeaseLoss{TaskID: "task", ExecutionID: "run", Lease: executor.LeaseRef{Token: "private-bearer", Generation: "7"}, Reason: executor.LeaseLossOwnerMismatch, ObservedAt: time.Now().UTC()}
	if err := r.RecordLeaseLoss(entry, loss, "confirmed"); err != nil {
		t.Fatal(err)
	}
	got, err := r.Read("worker")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastLeaseLoss == nil || got.LastLeaseLoss.TaskID != "task" || got.LastLeaseLoss.Reason != "owner_mismatch" || got.LastLeaseLoss.LeaseID == "" {
		t.Fatalf("loss missing from public registry: %+v", got)
	}
	raw, _ := os.ReadFile(r.entryPath("worker"))
	if strings.Contains(string(raw), "private-bearer") || strings.Contains(string(raw), "lease_token") {
		t.Fatal("raw token leaked")
	}
	replacement := entry
	replacement.PID++
	if err := r.Write(replacement); err != nil {
		t.Fatal(err)
	}
	if err := r.RecordLeaseLoss(entry, loss, "confirmed"); err == nil {
		t.Fatal("stale publisher overwrote replacement")
	}
	got, _ = r.Read("worker")
	if got.LastLeaseLoss != nil {
		t.Fatal("replacement received stale loss")
	}
}

func TestZeroObservedLossDoesNotDiscardLaterRecord(t *testing.T) {
	for _, wire := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "wire"}[wire], func(t *testing.T) {
			r, _ := NewAt(t.TempDir())
			entry := Entry{WorkerID: "worker", PID: 123, StartedAt: time.Now().UTC(), Exe: "engine", Mode: ModeForeground}
			if err := r.Write(entry); err != nil {
				t.Fatal(err)
			}
			old := executor.LeaseLoss{TaskID: "old", ExecutionID: "old-run", Reason: executor.LeaseLossExpired, ObservedAt: time.Now().Add(-time.Second)}
			if err := r.RecordLeaseLoss(entry, old, "confirmed"); err != nil {
				t.Fatal(err)
			}
			loss := executor.LeaseLoss{TaskID: "new", ExecutionID: "new-run", Lease: executor.LeaseRef{Token: "new-token"}, Reason: executor.LeaseLossOwnerMismatch}
			if wire {
				binding := executor.LeaseBinding{TaskID: loss.TaskID, ExecutionID: loss.ExecutionID, Lease: loss.Lease}
				err := daemonproto.DecodeLeaseLossError(executor.WithLeaseBinding(context.Background(), binding), daemonproto.LeaseLossError(loss))
				var decoded *executor.LeaseLostError
				if !errors.As(err, &decoded) {
					t.Fatal(err)
				}
				loss = decoded.Loss
			}
			if err := r.RecordLeaseLoss(entry, loss, "confirmed"); err != nil {
				t.Fatal(err)
			}
			got, err := r.Read(entry.WorkerID)
			if err != nil {
				t.Fatal(err)
			}
			if got.LastLeaseLoss.ExecutionID != "new-run" || got.LastLeaseLoss.ObservedAt.IsZero() {
				t.Fatalf("later zero-observed loss silently discarded: %+v", got.LastLeaseLoss)
			}
		})
	}
}

func TestLeaseLossPublicationNormalizesProjectRoot(t *testing.T) {
	r, _ := NewAt(t.TempDir())
	entry := Entry{WorkerID: "worker", PID: 123, StartedAt: time.Now().UTC(), Exe: "engine", Mode: ModeForeground, ProjectRoot: "/project"}
	if err := r.Write(entry); err != nil {
		t.Fatal(err)
	}
	publisher := entry
	publisher.ProjectRoot = "/project/./"
	loss := executor.LeaseLoss{TaskID: "task", ExecutionID: "run", Reason: executor.LeaseLossExpired}
	if err := r.RecordLeaseLoss(publisher, loss, "confirmed"); err != nil {
		t.Fatalf("equivalent root refused: %v", err)
	}
	publisher.ProjectRoot = "/other"
	if err := r.RecordLeaseLoss(publisher, loss, "confirmed"); err == nil {
		t.Fatal("different root accepted")
	}
}

func leaseLossRegistryFixture(t *testing.T) (*Registry, Entry, executor.LeaseLoss) {
	t.Helper()
	r, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entry := Entry{WorkerID: "worker", PID: 123, StartedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Exe: "engine", Mode: ModeForeground}
	if err := r.Write(entry); err != nil {
		t.Fatal(err)
	}
	loss := executor.LeaseLoss{TaskID: "task-a", ExecutionID: "run-a", Lease: executor.LeaseRef{Token: "token-a", Generation: "1"}, Reason: executor.LeaseLossOwnerMismatch, ObservedAt: entry.StartedAt.Add(time.Minute)}
	return r, entry, loss
}

func readLeaseLossRecord(t *testing.T, r *Registry, entry Entry) LeaseLossRecord {
	t.Helper()
	got, err := r.Read(entry.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastLeaseLoss == nil {
		t.Fatal("public loss record missing")
	}
	return *got.LastLeaseLoss
}

func TestLeaseLossEventOrdering(t *testing.T) {
	for _, test := range []struct {
		name     string
		delta    time.Duration
		replaces bool
	}{
		{name: "older", delta: -time.Second},
		{name: "equal"},
		{name: "newer", delta: time.Second, replaces: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, entry, first := leaseLossRegistryFixture(t)
			if err := r.RecordLeaseLoss(entry, first, "confirmed"); err != nil {
				t.Fatal(err)
			}
			want := readLeaseLossRecord(t, r, entry)
			second := first
			second.TaskID, second.ExecutionID, second.Lease.Token = "task-b", "run-b", "token-b"
			second.ObservedAt = first.ObservedAt.Add(test.delta)
			if err := r.RecordLeaseLoss(entry, second, "cleanup_pending"); err != nil {
				t.Fatal(err)
			}
			got := readLeaseLossRecord(t, r, entry)
			if test.replaces {
				if got.TaskID != second.TaskID || got.ExecutionID != second.ExecutionID || !got.ObservedAt.Equal(second.ObservedAt) || got.LeaseGeneration != "1" {
					t.Fatalf("newer same-worker loss was discarded: %+v", got)
				}
			} else if got != want {
				t.Fatalf("%s event replaced current loss: got %+v, want %+v", test.name, got, want)
			}
		})
	}
}

func TestLeaseLossCleanupPreservesEvent(t *testing.T) {
	for _, timestamp := range []string{"older", "newer", "zero"} {
		t.Run(timestamp, func(t *testing.T) {
			r, entry, loss := leaseLossRegistryFixture(t)
			if err := r.RecordLeaseLoss(entry, loss, "cleanup_pending"); err != nil {
				t.Fatal(err)
			}
			want := readLeaseLossRecord(t, r, entry)
			want.CleanupState = "confirmed"
			switch timestamp {
			case "older":
				loss.ObservedAt = loss.ObservedAt.Add(-time.Second)
			case "newer":
				loss.ObservedAt = loss.ObservedAt.Add(time.Second)
			case "zero":
				loss.ObservedAt = time.Time{}
			}
			if err := r.RecordLeaseLoss(entry, loss, "confirmed"); err != nil {
				t.Fatal(err)
			}
			if got := readLeaseLossRecord(t, r, entry); got != want {
				t.Fatalf("cleanup update changed event identity or time: got %+v, want %+v", got, want)
			}
		})
	}
}

func TestLeaseLossRejectsInconsistentExecution(t *testing.T) {
	for _, state := range []string{"cleanup_pending", "confirmed"} {
		t.Run(state, func(t *testing.T) {
			for _, test := range []struct {
				name   string
				change func(*executor.LeaseLoss)
			}{
				{name: "task", change: func(loss *executor.LeaseLoss) { loss.TaskID = "other-task" }},
				{name: "lease", change: func(loss *executor.LeaseLoss) { loss.Lease.Token = "other-token" }},
				{name: "generation", change: func(loss *executor.LeaseLoss) { loss.Lease.Generation = "2" }},
				{name: "reason", change: func(loss *executor.LeaseLoss) { loss.Reason = executor.LeaseLossNotFound }},
			} {
				t.Run(test.name, func(t *testing.T) {
					r, entry, loss := leaseLossRegistryFixture(t)
					if err := r.RecordLeaseLoss(entry, loss, state); err != nil {
						t.Fatal(err)
					}
					before, err := os.ReadFile(r.entryPath(entry.WorkerID))
					if err != nil {
						t.Fatal(err)
					}
					test.change(&loss)
					if err := r.RecordLeaseLoss(entry, loss, "cleanup_pending"); err == nil {
						t.Fatal("inconsistent same-execution identity was accepted")
					}
					after, err := os.ReadFile(r.entryPath(entry.WorkerID))
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(before, after) {
						t.Fatal("refused identity changed registry entry bytes")
					}
				})
			}
		})
	}
}

func TestLeaseLossCleanupCannotRegress(t *testing.T) {
	for _, state := range []string{"cleanup_pending", "cleanup_unavailable"} {
		t.Run(state, func(t *testing.T) {
			r, entry, loss := leaseLossRegistryFixture(t)
			if err := r.RecordLeaseLoss(entry, loss, "confirmed"); err != nil {
				t.Fatal(err)
			}
			want := readLeaseLossRecord(t, r, entry)
			loss.ObservedAt = loss.ObservedAt.Add(time.Second)
			if err := r.RecordLeaseLoss(entry, loss, state); err != nil {
				t.Fatal(err)
			}
			if got := readLeaseLossRecord(t, r, entry); got != want {
				t.Fatalf("confirmed cleanup regressed: got %+v, want %+v", got, want)
			}
		})
	}
}
