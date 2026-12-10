package logtail

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

func writeSink(t *testing.T, path string, lines ...string) {
	t.Helper()
	sink, err := logsink.Open(path, logsink.Options{CaptureInventory: &redaction.Inventory{}, Redactor: logsink.NewRedactor(nil), MaxAge: 0})
	if err != nil {
		t.Fatalf("Open sink: %v", err)
	}
	for _, ln := range lines {
		if _, err := sink.Write([]byte(ln + "\n")); err != nil {
			t.Fatalf("Write sink: %v", err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatalf("Close sink: %v", err)
	}
}

// TestResolveLogPathRejectsUnsafeWorkerIDs pins the up-front id grammar: a
// traversal/separator id is a named refusal that still names the offending id,
// not an indirect registry error. The grammar is the registry's own rule.
func TestResolveLogPathRejectsUnsafeWorkerIDs(t *testing.T) {
	base := t.TempDir()
	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../x", "a/b", `a\b`, "..", ".hidden"} {
		path, err := tl.ResolveLogPath(id)
		if err == nil {
			t.Fatalf("ResolveLogPath(%q) = %q, want a named refusal", id, path)
		}
		if !errors.Is(err, ErrInvalidWorkerID) {
			t.Errorf("ResolveLogPath(%q) error %v does not wrap ErrInvalidWorkerID", id, err)
		}
		if !strings.Contains(err.Error(), strconv.Quote(id)) {
			t.Errorf("ResolveLogPath(%q) error %v does not name the id", id, err)
		}
	}
}

// TestResolveLogPathRefusesRegistryPathOutsideBaseDir: a registry entry's
// recorded LogPath is trusted only when it is the conventional sink path; an
// entry pointing outside the log directory is a named refusal and nothing is
// read from the outside file.
func TestResolveLogPathRefusesRegistryPathOutsideBaseDir(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.log")
	sentinel := "outside-log-sentinel-0123456789"
	if err := os.WriteFile(outside, []byte(sentinel+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := runtimeregistry.NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Write(runtimeregistry.Entry{
		WorkerID: "worker-escape",
		PID:      os.Getpid(),
		Mode:     runtimeregistry.ModeHeadless,
		LogPath:  outside,
	}); err != nil {
		t.Fatalf("registry Write: %v", err)
	}

	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	path, err := tl.ResolveLogPath("worker-escape")
	if err == nil {
		t.Fatalf("ResolveLogPath = %q, want refusal for an outside registry LogPath", path)
	}
	if !errors.Is(err, ErrUnsafeLogPath) {
		t.Errorf("error %v does not wrap ErrUnsafeLogPath", err)
	}

	data, err := tl.Tail("worker-escape", 10)
	if err == nil {
		t.Fatalf("Tail = %q, want refusal", data)
	}
	if strings.Contains(string(data), sentinel) {
		t.Errorf("tail read the outside registry LogPath:\n%s", data)
	}
}

// TestTailSymlinkEscapeRefused pins the no-follow reader: a conventional sink
// path that is a symlink to a file outside baseDir is refused and its target's
// bytes are never returned.
func TestTailSymlinkEscapeRefused(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(t.TempDir(), "target.log")
	sentinel := "symlink-escape-sentinel-0123456789"
	if err := os.WriteFile(target, []byte(sentinel+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, "evil.log")); err != nil {
		t.Fatal(err)
	}

	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	data, err := tl.Tail("evil", 10)
	if err == nil {
		t.Fatalf("Tail = %q, want refusal for a symlinked sink", data)
	}
	if strings.Contains(string(data), sentinel) {
		t.Errorf("tail followed the symlink:\n%s", data)
	}
}

// TestResolveLogPathValidIDUnchanged is the control: a valid id still resolves
// to <baseDir>/<id>.log and tails normally.
func TestResolveLogPathValidIDUnchanged(t *testing.T) {
	base := t.TempDir()
	writeSink(t, filepath.Join(base, "worker-ok.log"), "hello-from-ok")

	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	path, err := tl.ResolveLogPath("worker-ok")
	if err != nil {
		t.Fatalf("ResolveLogPath: %v", err)
	}
	if want := filepath.Join(base, "worker-ok.log"); path != want {
		t.Errorf("ResolveLogPath = %q, want %q", path, want)
	}
	got, err := tl.Tail("worker-ok", 10)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if !strings.Contains(string(got), "hello-from-ok") {
		t.Errorf("tail missing content:\n%s", got)
	}
}

// TestTailViaRegistryLogPath: the tailer resolves the sink via the runtime
// registry entry's recorded LogPath and returns its tail.
func TestTailViaRegistryLogPath(t *testing.T) {
	base := t.TempDir()
	logPath := filepath.Join(base, "worker-abc.log")
	writeSink(t, logPath, "first", "second", "third")

	reg, err := runtimeregistry.NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Write(runtimeregistry.Entry{
		WorkerID: "worker-abc",
		PID:      os.Getpid(),
		Mode:     runtimeregistry.ModeHeadless,
		LogPath:  logPath,
	}); err != nil {
		t.Fatalf("registry Write: %v", err)
	}

	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tl.Tail("worker-abc", 100)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if !strings.Contains(string(got), "first") || !strings.Contains(string(got), "third") {
		t.Errorf("tail missing lines:\n%s", got)
	}
}

// TestTailFallbackConventionalPath: with no registry entry, the tailer falls
// back to <baseDir>/<id>.log.
func TestTailFallbackConventionalPath(t *testing.T) {
	base := t.TempDir()
	logPath := filepath.Join(base, "worker-fallback.log")
	writeSink(t, logPath, "line-a", "line-b")

	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tl.Tail("worker-fallback", 10)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if !strings.Contains(string(got), "line-b") {
		t.Errorf("expected fallback tail, got:\n%s", got)
	}
}

// TestTailRespectsLineCount: only the last n lines are returned.
func TestTailRespectsLineCount(t *testing.T) {
	base := t.TempDir()
	writeSink(t, filepath.Join(base, "w.log"),
		"row1", "row2", "row3", "row4", "row5")

	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tl.Tail("w", 2)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if n := strings.Count(string(got), "row"); n != 2 {
		t.Errorf("expected 2 lines, got %d:\n%s", n, got)
	}
}

// TestTailMissingIsNotExist: a missing sink surfaces os.IsNotExist so callers
// can render an actionable message.
func TestTailMissingIsNotExist(t *testing.T) {
	base := t.TempDir()
	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tl.Tail("ghost", 10)
	if err == nil {
		t.Fatal("expected error for missing sink")
	}
	if !os.IsNotExist(err) {
		t.Errorf("expected os.IsNotExist, got %v", err)
	}
}

// TestTailIncludesCrashSection: the tailer appends the worker's crash dump,
// labelled and redacted, after the ordinary log tail.
func TestTailIncludesCrashSection(t *testing.T) {
	secret := "logtailcrashsecretvalue0123456789"
	t.Setenv("WEFT_API_TOKEN", secret)

	base := t.TempDir()
	logPath := filepath.Join(base, "worker-crash.log")
	writeSink(t, logPath, "ordinary log line")
	f, err := logsink.OpenCaptureFile(logPath+".crash", "crash", &redaction.Inventory{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(
		"SIGQUIT: quit\ngoroutine 3 [running]:\ntoken=" + secret + "\n")); err != nil {
		t.Fatalf("write crash file: %v", err)
	}
	_ = f.Close()

	reg, err := runtimeregistry.NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Write(runtimeregistry.Entry{
		WorkerID: "worker-crash",
		PID:      os.Getpid(),
		Mode:     runtimeregistry.ModeHeadless,
		LogPath:  logPath,
	}); err != nil {
		t.Fatalf("registry Write: %v", err)
	}

	tl, err := NewAt(base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tl.Tail("worker-crash", 100)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	s := string(got)
	if !strings.Contains(s, "ordinary log line") {
		t.Errorf("missing ordinary tail:\n%s", s)
	}
	if !strings.Contains(s, "SIGQUIT: quit") || !strings.Contains(s, "goroutine 3 [running]:") {
		t.Errorf("missing crash dump in the tail:\n%s", s)
	}
	if strings.Contains(s, secret) {
		t.Errorf("raw secret leaked through the crash section:\n%s", s)
	}
	headerAt := strings.Index(s, "crash output")
	if headerAt < 0 {
		t.Fatalf("crash section is not labelled:\n%s", s)
	}
	if strings.Index(s, "ordinary log line") > headerAt {
		t.Errorf("crash section precedes the log tail:\n%s", s)
	}
}
