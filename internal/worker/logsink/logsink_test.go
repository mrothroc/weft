package logsink

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// noRedact is a redactor with no secrets/patterns disabled — actually the
// pattern set is always on; tests that assert raw bytes use content that no
// pattern matches.
func plainRedactor() *Redactor { return NewRedactor(nil) }

func newTestSink(t *testing.T, opt Options) (*Sink, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "runtime", "workers")
	path := filepath.Join(dir, "worker-test.log")
	if opt.Redactor == nil {
		opt.Redactor = plainRedactor()
	}
	s, err := Open(path, opt)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s, path
}

func TestSinkWritesFileWith0600AndDir0700(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix mode bits")
	}
	s, path := newTestSink(t, Options{})
	if _, err := s.Write([]byte("hello world\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("log file mode = %o, want 0600", got)
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Errorf("log dir mode = %o, want 0700", got)
	}
}

func TestSinkPathIsOutsideCredentialDir(t *testing.T) {
	// The runtime registry base (and thus the sink) must be under
	// .weft/runtime/workers, never the .weft/workers credential dir.
	s, path := newTestSink(t, Options{})
	defer func() { _ = s.Close() }()
	if strings.Contains(path, filepath.Join(".weft", "workers")) &&
		!strings.Contains(path, filepath.Join("runtime", "workers")) {
		t.Fatalf("sink path %q is under the credential dir", path)
	}
	if !strings.Contains(path, filepath.Join("runtime", "workers")) {
		t.Fatalf("sink path %q is not under runtime/workers", path)
	}
}

func TestSinkRepairsLooseFileAndDirMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix mode bits")
	}
	dir := filepath.Join(t.TempDir(), "runtime", "workers")
	if err := os.MkdirAll(dir, 0o755); err != nil { // deliberately loose
		t.Fatal(err)
	}
	path := filepath.Join(dir, "w.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil { // loose
		t.Fatal(err)
	}
	s, err := Open(path, Options{Redactor: plainRedactor()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()

	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode not repaired: %o", fi.Mode().Perm())
	}
	di, _ := os.Stat(dir)
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode not repaired: %o", di.Mode().Perm())
	}
}

// TestSinkRotatesAtSizeThreshold asserts a long-running worker cannot exhaust
// disk: writes past the size threshold roll the active file into <path>.1 and
// leave the active file small.
func TestSinkRotatesAtSizeThreshold(t *testing.T) {
	s, path := newTestSink(t, Options{
		MaxSizeBytes: 64,
		MaxAge:       0, // disable age rotation for this test
		MaxBackups:   3,
	})

	line := strings.Repeat("a", 20) + "\n" // 21 bytes
	for i := 0; i < 10; i++ {
		if _, err := s.Write([]byte(line)); err != nil {
			t.Fatalf("Write %d: %v", i, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// A .1 backup must exist (rotation happened).
	if _, err := os.Stat(backupPath(path, 1)); err != nil {
		t.Fatalf("expected rotated backup %s: %v", backupPath(path, 1), err)
	}
	// Active file must be under the threshold.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat active: %v", err)
	}
	if fi.Size() > 64 {
		t.Errorf("active file %d bytes exceeds MaxSizeBytes 64", fi.Size())
	}
	// Retention: no <path>.4 (MaxBackups=3).
	if _, err := os.Stat(backupPath(path, 4)); err == nil {
		t.Errorf("backup %s exists but MaxBackups=3", backupPath(path, 4))
	}
}

// TestSinkRotatesAtAgeThreshold drives rotation purely by the age threshold via
// an injected clock, with a huge size cap so only age can trigger it.
func TestSinkRotatesAtAgeThreshold(t *testing.T) {
	now := time.Unix(0, 0)
	clock := func() time.Time { return now }
	s, path := newTestSink(t, Options{
		MaxSizeBytes: 1 << 20, // large: size never triggers
		MaxAge:       time.Minute,
		MaxBackups:   2,
		now:          clock,
	})

	if _, err := s.Write([]byte("first\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	// Advance the clock past MaxAge and write again → age rotation.
	now = now.Add(2 * time.Minute)
	if _, err := s.Write([]byte("second\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	b1, err := os.ReadFile(backupPath(path, 1))
	if err != nil {
		t.Fatalf("expected age-rotated backup: %v", err)
	}
	if !strings.Contains(string(b1), "first") {
		t.Errorf("backup should hold pre-rotation line, got %q", b1)
	}
	active, _ := os.ReadFile(path)
	if !strings.Contains(string(active), "second") {
		t.Errorf("active should hold post-rotation line, got %q", active)
	}
}

// TestSinkTruncatesOversizeRecord asserts a single record larger than
// MaxSizeBytes is truncated so the retention bound holds.
func TestSinkTruncatesOversizeRecord(t *testing.T) {
	s, path := newTestSink(t, Options{MaxSizeBytes: 128, MaxAge: 0, MaxBackups: 2})
	huge := strings.Repeat("Z", 4096) + "\n"
	if _, err := s.Write([]byte(huge)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if fi.Size() > 128 {
		t.Errorf("record not truncated: file is %d bytes, MaxSizeBytes=128", fi.Size())
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "truncated") {
		t.Errorf("expected truncation marker, got %q", data)
	}
}

// TestSinkForceFlushDoesNotSplitSecret is the regression test for the review
// HIGH: a newline-free flood that pushes the buffer past forceFlushThreshold with
// an exact secret straddling the flush cut must NOT leak either half. SafeSplit
// backs the cut up so the secret stays whole for redaction.
func TestSinkForceFlushDoesNotSplitSecret(t *testing.T) {
	secret := "at-STRADDLINGsecret0123456789abcdefADDLINGsecret0123456789abcdef"
	red := NewRedactor([]string{secret})
	s, path := newTestSink(t, Options{Redactor: red, MaxAge: 0, MaxSizeBytes: 1 << 30})

	// Build one newline-free write that exceeds forceFlushThreshold with the
	// secret positioned so the natural cut (len-carryBytes) lands INSIDE it:
	//   prefix(threshold) | secret | suffix(carryBytes-4)
	// => cut = totalLen-carry = threshold+len(secret)-4, which is strictly inside
	// the secret. Without SafeSplit the flushed prefix would carry a partial
	// secret and leak it.
	var b []byte
	b = append(b, []byte(strings.Repeat("x", forceFlushThreshold))...)
	b = append(b, []byte(secret)...)
	b = append(b, []byte(strings.Repeat("y", carryBytes-4))...)
	if _, err := s.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytesContains(data, secret) {
		t.Errorf("force-flush split leaked the secret onto disk")
	}
	if !strings.Contains(string(data), redactionMarker) {
		t.Errorf("expected redaction marker after force-flush, got none")
	}
}

func bytesContains(b []byte, s string) bool { return strings.Contains(string(b), s) }

// TestTruncateRecordTinyMaxSize asserts the truncation math holds even when
// maxSize is smaller than the marker itself.
func TestTruncateRecordTinyMaxSize(t *testing.T) {
	for _, max := range []int64{5, 10, 20, 64, 128} {
		out := truncateRecord([]byte(strings.Repeat("Z", 10000)), max)
		if int64(len(out)) > max {
			t.Errorf("truncateRecord(max=%d) produced %d bytes", max, len(out))
		}
	}
}

func TestSinkWriteReturnsInputLength(t *testing.T) {
	s, _ := newTestSink(t, Options{})
	defer func() { _ = s.Close() }()
	// "authorization: bearer x" would be redacted (fewer bytes on disk) but
	// Write must still report the input length consumed.
	in := []byte("Authorization: Bearer eyJabc.def.ghi\n")
	n, err := s.Write(in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(in) {
		t.Errorf("Write returned %d, want %d", n, len(in))
	}
}
