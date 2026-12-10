package logsink

import (
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/redaction"
)

// writeCrashFile writes raw crash bytes the way the Go runtime would: straight
// to the file, never through a Sink.
func writeCrashFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := writeMarkedFixture(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write crash file: %v", err)
	}
}

// TestTailCrashAbsentIsNotAnError: a worker that never crashed has no crash
// file, and that must be a silent no-op, not an error.
func TestTailCrashAbsentIsNotAnError(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "worker.log")
	if _, found, err := TailCrash(logPath, 50); err != nil || found {
		t.Fatalf("TailCrash with no crash file = (found %v, err %v), want (false, nil)", found, err)
	}
}

// TestTailCrashReadsTheRuntimeDump: the SIGQUIT dump the runtime writes to the
// sibling file is returned, bounded by lines.
func TestTailCrashReadsTheRuntimeDump(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "worker.log")
	writeCrashFile(t, CrashPath(logPath), "SIGQUIT: quit\n\ngoroutine 1 [running]:\nmain.main()\n\t/tmp/x.go:5 +0x1\n")

	got, found, err := TailCrash(logPath, 50)
	if err != nil || !found {
		t.Fatalf("TailCrash = (found %v, err %v), want found", found, err)
	}
	if !strings.Contains(string(got), "SIGQUIT: quit") {
		t.Errorf("crash section missing the signal line:\n%s", got)
	}
	if !strings.Contains(string(got), "goroutine 1 [running]:") {
		t.Errorf("crash section missing the goroutine line:\n%s", got)
	}
}

// TestTailCrashRespectsLineBound: the crash section is bounded by the same
// lines argument the caller uses for the log, and reports the HEAD of the dump —
// where the signal or panic line and the offending goroutine are.
func TestTailCrashRespectsLineBound(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "worker.log")
	writeCrashFile(t, CrashPath(logPath), "one\ntwo\nthree\nfour\nfive\n")

	got, found, err := TailCrash(logPath, 2)
	if err != nil || !found {
		t.Fatalf("TailCrash = (found %v, err %v), want found", found, err)
	}
	if strings.Contains(string(got), "five") || strings.Contains(string(got), "three") {
		t.Errorf("crash section not bounded to the first 2 lines:\n%s", got)
	}
	if !strings.Contains(string(got), "one") {
		t.Errorf("crash section missing the head line:\n%s", got)
	}
}

// TestTailCrashRedactsOnRead is the defence-in-depth check: the file is raw by
// construction (the runtime writes it), so redaction must happen when it is
// read. A known secret env value and a token-shaped string are both masked.
func TestTailCrashRedactsOnRead(t *testing.T) {
	secret := "crashsecretsupersecretvalue01"
	t.Setenv("WEFT_API_TOKEN", secret)

	logPath := filepath.Join(t.TempDir(), "worker.log")
	writeCrashFile(t, CrashPath(logPath),
		"goroutine 4 [chan receive]:\n"+
			"main.run()\n"+
			"\t/tmp/x.go:11 +0x2 token="+secret+"\n"+
			"Authorization: Bearer sk-abcdefghijklmnopqrstuvwxyz\n")

	got, found, err := TailCrash(logPath, 50)
	if err != nil || !found {
		t.Fatalf("TailCrash = (found %v, err %v), want found", found, err)
	}
	if strings.Contains(string(got), secret) {
		t.Errorf("exact secret leaked out of the crash section:\n%s", got)
	}
	if strings.Contains(string(got), "sk-abcdefghijklmnopqrstuvwxyz") {
		t.Errorf("token-shaped secret leaked out of the crash section:\n%s", got)
	}
	if !strings.Contains(string(got), "[REDACTED]") {
		t.Errorf("expected [REDACTED] markers in the crash section:\n%s", got)
	}
}

// TestTailWithCrashAppendsSectionOnlyWhenPresent: the ordinary tail is
// unchanged, and the labelled crash section follows it only when the file
// exists.
func TestTailWithCrashAppendsSectionOnlyWhenPresent(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "worker.log")
	sink, err := Open(logPath, Options{CaptureInventory: &redaction.Inventory{}, Redactor: NewRedactor(nil), MaxAge: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Write([]byte("ordinary line\n")); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}

	got, hasCrash, err := TailWithCrash(logPath, 50)
	if err != nil {
		t.Fatalf("TailWithCrash: %v", err)
	}
	if hasCrash {
		t.Errorf("reported a crash section with no crash file")
	}
	if strings.Contains(string(got), CrashSectionHeader) {
		t.Errorf("labelled a crash section with no crash file:\n%s", got)
	}
	if !strings.Contains(string(got), "ordinary line") {
		t.Errorf("missing ordinary tail:\n%s", got)
	}

	writeCrashFile(t, CrashPath(logPath), "SIGQUIT: quit\ngoroutine 1 [running]:\n")
	got, hasCrash, err = TailWithCrash(logPath, 50)
	if err != nil {
		t.Fatalf("TailWithCrash: %v", err)
	}
	if !hasCrash {
		t.Fatal("crash file present but no section reported")
	}
	s := string(got)
	headerAt := strings.Index(s, CrashSectionHeader)
	if headerAt < 0 {
		t.Fatalf("missing crash section header:\n%s", s)
	}
	if !strings.Contains(s, "ordinary line") {
		t.Errorf("crash section replaced the ordinary tail:\n%s", s)
	}
	if !strings.Contains(s[headerAt:], "SIGQUIT: quit") {
		t.Errorf("crash dump not after the header:\n%s", s)
	}
	if strings.Index(s, "ordinary line") > headerAt {
		t.Errorf("crash section precedes the ordinary tail:\n%s", s)
	}
}

// TestTailPlainStillWorks: the crash-free Tail wrapper keeps its old contract.
func TestTailPlainStillWorks(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "worker.log")
	sink, err := Open(logPath, Options{CaptureInventory: &redaction.Inventory{}, Redactor: NewRedactor(nil), MaxAge: 0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Write([]byte("a\nb\n")); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := Tail(logPath, 50)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if strings.Contains(string(got), CrashSectionHeader) {
		t.Errorf("no crash file, but a section was appended:\n%s", got)
	}
	if !strings.Contains(string(got), "b") {
		t.Errorf("missing tail:\n%s", got)
	}
}

// TestCrashPathIsASibling: the crash file lives beside the log, derived the same
// way everywhere.
func TestCrashPathIsASibling(t *testing.T) {
	if got, want := CrashPath("/x/w.log"), "/x/w.log.crash"; got != want {
		t.Errorf("CrashPath = %q, want %q", got, want)
	}
}
