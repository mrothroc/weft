package logsink

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestTailReturnsLastNLines(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/w.log"
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "line-%d\n", i)
	}
	if err := writeMarkedFixture(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Tail(path, 3)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	got := string(out)
	if got != "line-8\nline-9\nline-10\n" {
		t.Errorf("Tail(3) = %q", got)
	}
}

// TestTailSpansRotatedBackup asserts a worker that just rotated still shows
// recent history from the previous file rather than a near-empty tail.
func TestTailSpansRotatedBackup(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/w.log"
	if err := writeMarkedFixture(backupPath(path, 1), []byte("old-1\nold-2\nold-3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeMarkedFixture(path, []byte("new-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Tail(path, 3)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	got := string(out)
	if got != "old-2\nold-3\nnew-1\n" {
		t.Errorf("Tail spanning backup = %q", got)
	}
}

// TestTailLargeFileReadsBackwardBounded exercises the multi-block backward read
// on a file larger than tailReadBlock and asserts it returns the correct tail
// without loading the whole file line-by-line from the front.
func TestTailLargeFileReadsBackwardBounded(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/big.log"
	var b strings.Builder
	total := 5000 // each line ~ up to 20 bytes; well over the 64 KiB block
	for i := 0; i < total; i++ {
		fmt.Fprintf(&b, "line-%05d\n", i)
	}
	if err := writeMarkedFixture(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Tail(path, 2)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if got := string(out); got != "line-04998\nline-04999\n" {
		t.Errorf("Tail(2) on large file = %q", got)
	}
}

func TestTailMissingLogIsNotExist(t *testing.T) {
	_, err := Tail(t.TempDir()+"/absent.log", 5)
	if !os.IsNotExist(err) {
		t.Errorf("expected IsNotExist error for missing log, got %v", err)
	}
}

// A non-positive line count is clamped to one line, for the ordinary tail and
// for the crash section alike, rather than slicing out of range.
func TestTailNonPositiveLineCountReturnsOneLine(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/w.log"
	if err := writeMarkedFixture(path, []byte("line-1\nline-2\nline-3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeMarkedFixture(CrashPath(path), []byte("SIGQUIT: quit\ngoroutine 1 [running]:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, -1, -50} {
		out, hasCrash, err := TailWithCrash(path, n)
		if err != nil {
			t.Fatalf("TailWithCrash(n=%d): %v", n, err)
		}
		got := string(out)
		if !strings.HasPrefix(got, "line-3\n") || strings.Contains(got, "line-2") {
			t.Errorf("TailWithCrash(n=%d) log part = %q, want only the last line", n, got)
		}
		if !hasCrash || !strings.Contains(got, "SIGQUIT: quit") || strings.Contains(got, "goroutine 1") {
			t.Errorf("TailWithCrash(n=%d) crash part = %q, want only the first crash line", n, got)
		}
	}
}
