//go:build darwin || linux

package main

import (
	"bytes"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSlotRecordCompatibility pins the one-line holder record to the checked-in
// fixture, in the format every participating repository's helper writes: this
// reader parses it and this writer reproduces it byte for byte for the same pid,
// since and cwd. It touches only this package and t.TempDir.
func TestSlotRecordCompatibility(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "slot-record-v1"))
	if err != nil {
		t.Fatal(err)
	}
	pid, since, cwd, ok := parseHolderRecord(fixture)
	if !ok || pid != 4242 || since != "2026-01-02T15:04:05Z" || cwd != "/tmp/weft worktree" {
		t.Fatalf("parsed fixture pid=%d since=%q cwd=%q ok=%v", pid, since, cwd, ok)
	}
	parsed, err := time.Parse(time.RFC3339, since)
	if err != nil {
		t.Fatal(err)
	}
	if got := holderRecord(pid, parsed, cwd); got != string(fixture) {
		t.Fatalf("publish format %q is not byte-identical to fixture %q", got, fixture)
	}
}

// TestPublishMatchesReferenceFormat proves what publish actually writes round-trips
// through the reader and the reference formatter, with cwd (which may contain
// spaces) kept last.
func TestPublishMatchesReferenceFormat(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "0")
	file, err := openNamespaceFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := publish(file); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := readSlot(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, since, cwd, ok := parseHolderRecord(data)
	if !ok || pid != os.Getpid() {
		t.Fatalf("publish record %q (ok=%v pid=%d)", data, ok, pid)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if cwd != wd {
		t.Fatalf("published cwd %q, want %q", cwd, wd)
	}
	parsed, err := time.Parse(time.RFC3339, since)
	if err != nil {
		t.Fatal(err)
	}
	if got := holderRecord(pid, parsed, cwd); got != string(data) {
		t.Fatalf("published %q is not the reference format", data)
	}
}

func TestReleaseClearsHolderRecord(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	file, slot, err := acquire(root, 2, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, strconv.Itoa(slot))
	data, err := readSlot(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "pid="+strconv.Itoa(os.Getpid())+" ") {
		t.Fatalf("holder did not publish its record: %q", data)
	}
	release(file)
	data, err = readSlot(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Fatalf("released slot still names a holder: %q", data)
	}
}

func TestHolderReportWording(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	// Slot 0: a live holder.
	live := holderRecord(os.Getpid(), time.Now(), "/tmp/live worktree")
	writeRecord(t, root, "0", live)
	// Slot 1: held with no published record.
	if err := os.WriteFile(filepath.Join(root, "1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Slot 2: a stale record naming an exited process.
	exited := exec.Command("/bin/sh", "-c", "exit 0")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	stale := holderRecord(exited.Process.Pid, time.Now(), "/gone/worktree")
	writeRecord(t, root, "2", stale)
	// Slot 3: a holder window the reader cannot open.
	if err := os.Mkdir(filepath.Join(root, "3"), 0700); err != nil {
		t.Fatal(err)
	}
	lines := holderReport(root, 4)
	if len(lines) != 4 {
		t.Fatalf("want one line per slot, got %q", lines)
	}
	if !strings.Contains(lines[0], "held by pid ") || !strings.Contains(lines[0], "/tmp/live worktree") {
		t.Fatalf("live holder line %q", lines[0])
	}
	if !strings.Contains(lines[1], "did not publish a record") {
		t.Fatalf("unpublished holder line %q", lines[1])
	}
	if !strings.Contains(lines[2], "stale record names exited pid") || !strings.Contains(lines[2], strconv.Itoa(exited.Process.Pid)) {
		t.Fatalf("stale holder line %q", lines[2])
	}
	if !strings.Contains(lines[3], "holder unreadable") {
		t.Fatalf("unreadable holder line %q", lines[3])
	}
}

func writeRecord(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWaiterLogsHolderReport(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	first, _, err := acquire(root, 2, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := acquire(root, 2, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	var logged lockedBuffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	done := make(chan struct{})
	go func() {
		file, _, err := acquire(root, 2, 2, nil)
		if err == nil && file != nil {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		}
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(logged.String(), "held by pid") == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	report := logged.String()
	release(first)
	release(second)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not finish after both slots were released")
	}
	if count := strings.Count(report, "held by pid "+strconv.Itoa(os.Getpid())+" "); count != 2 {
		t.Fatalf("waiter did not name both holders:\n%s", report)
	}
	if wd, err := os.Getwd(); err == nil && !strings.Contains(report, wd) {
		t.Fatalf("waiter report lacks holder cwd %q:\n%s", wd, report)
	}
}

// lockedBuffer serializes the logger's writes against the test's reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
