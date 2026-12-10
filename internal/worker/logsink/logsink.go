// Package logsink is the headless-worker log sink: a redacting, size/age-rotating
// io.WriteCloser that captures a detached worker's stdout+stderr to a file under
// ~/.weft/runtime/workers/<id>.log (mode 0600), plus the reader behind
// `weft worker logs <id>`.
//
// CAPTURE-BOUNDARY CONTRACT: a separate same-binary collector owns blocking
// raw stdout/stderr pipes, a preformatted structured pipe, framed owned sources,
// and a runtime crash pipe. Producer-local shared redaction.Stream state sanitizes
// original bytes before rendering and WriteCaptured; shared unframed descriptors
// mask contiguous credential fragments at the admission floor. Runtime freezes
// cannot freeze readers.
// No raw log file is ever a producer's stdout/stderr or crash-output destination.
// Legacy direct Sink.Write callers retain this package's line-oriented redactor.
//
// SECURITY BOUNDARY: the sink writes under ~/.weft/runtime/workers/ (the runtime
// registry dir), NEVER under ~/.weft/workers/ (the credential dir). See
// internal/worker/runtimeregistry for the sibling non-secret registry.
package logsink

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/storepaths"
)

const (
	// DefaultMaxSizeBytes rotates the active log at 10 MiB.
	DefaultMaxSizeBytes int64 = 10 << 20
	// DefaultMaxAge rotates the active log once it is a day old.
	DefaultMaxAge = 24 * time.Hour
	// DefaultMaxBackups retains this many rotated files (<path>.1 .. <path>.N).
	DefaultMaxBackups = 5

	// forceFlushThreshold bounds the in-memory partial-line buffer: a
	// newline-free flood is force-flushed once the buffer grows past this.
	forceFlushThreshold = 1 << 20 // 1 MiB
	// carryBytes is retained (un-flushed) at each force-flush so a secret
	// straddling the flush point is still redacted on the next pass. Larger than
	// any realistic single token.
	carryBytes = 8 << 10 // 8 KiB

	fileMode = 0o600
	dirMode  = 0o700
)

// truncationMarkerFmt is appended when a single record exceeds MaxSizeBytes.
const truncationMarkerFmt = "…[truncated %d bytes]\n"

// Options configure a Sink. Zero fields take the Default* values.
type Options struct {
	// CaptureInventory enables exclusive capture-owned generation creation.
	CaptureInventory *redaction.Inventory
	// ObserveOpen audits a validated create path before its filesystem effect.
	ObserveOpen  func(string)
	ObserveWrite func(string, []byte)
	// MaxSizeBytes is the size at which the active file rotates. <=0 => default.
	MaxSizeBytes int64
	// MaxAge is the age at which the active file rotates. <0 => default; 0 =>
	// age-based rotation disabled.
	MaxAge time.Duration
	// MaxBackups is how many rotated files to retain. <0 => default; 0 => keep
	// none (rotation still bounds the active file).
	MaxBackups int
	// Redactor scrubs secrets from each line. nil => DefaultRedactor(os.Environ()).
	Redactor *Redactor

	// now is a test seam for the clock. nil => time.Now.
	now func() time.Time
}

// Sink is a redacting, rotating io.WriteCloser. Construct with Open.
type Sink struct {
	captureInventory *redaction.Inventory
	observeOpen      func(string)
	observeWrite     func(string, []byte)
	path             string
	maxSize          int64
	maxAge           time.Duration
	maxBackups       int
	redactor         *Redactor
	now              func() time.Time

	mu       sync.Mutex
	f        *os.File
	size     int64
	openedAt time.Time
	buf      []byte
	closed   bool
}

// Open creates (or appends to) the sink file at path with mode 0600, creating
// its parent directory 0700, and returns a ready Sink. An existing file/dir has
// its mode repaired to 0600/0700.
func Open(path string, opt Options) (*Sink, error) {
	if opt.Redactor == nil {
		opt.Redactor = DefaultRedactor(os.Environ())
	}
	if err := opt.Redactor.AdmissionError(); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, fmt.Errorf("logsink: path is required")
	}
	if opt.CaptureInventory != nil {
		if err := opt.CaptureInventory.AdmitForGenerated(GeneratedPaths(path, opt.MaxBackups)); err != nil {
			return nil, err
		}
	}
	checked, err := checkLogDestinations(path, opt.MaxBackups)
	if err != nil {
		return nil, err
	}
	defer func() { _ = checked.Close() }()
	path = checked.Path
	dir := filepath.Dir(path)
	parentName := filepath.Dir(checked.Name)
	if err := checked.Root.MkdirAll(parentName, dirMode); err != nil {
		return nil, fmt.Errorf("logsink: create dir %s: %w", dir, err)
	}
	// Repair a pre-existing loose dir mode (MkdirAll no-ops on an existing dir).
	if err := checked.Root.Chmod(parentName, dirMode); err != nil {
		return nil, fmt.Errorf("logsink: chmod dir %s: %w", dir, err)
	}

	s := &Sink{
		path:             path,
		captureInventory: opt.CaptureInventory,
		observeOpen:      opt.ObserveOpen,
		observeWrite:     opt.ObserveWrite,
		maxSize:          DefaultMaxSizeBytes,
		maxAge:           DefaultMaxAge,
		maxBackups:       DefaultMaxBackups,
		redactor:         opt.Redactor,
		now:              opt.now,
	}
	if opt.MaxSizeBytes > 0 {
		s.maxSize = opt.MaxSizeBytes
	}
	if opt.MaxAge >= 0 {
		s.maxAge = opt.MaxAge
	}
	if opt.MaxBackups >= 0 {
		s.maxBackups = opt.MaxBackups
	}
	if s.redactor == nil {
		s.redactor = DefaultRedactor(os.Environ())
	}
	if s.now == nil {
		s.now = time.Now
	}

	if err := s.openActive(); err != nil {
		return nil, err
	}
	return s, nil
}

// openActive opens the active log file for append, repairs its mode, and seeds
// size/openedAt.
func (s *Sink) openActive() error {
	if s.observeOpen != nil {
		s.observeOpen(s.path)
	}
	var f *os.File
	var err error
	if s.captureInventory != nil {
		f, err = OpenCaptureFile(s.path, "ordinary", s.captureInventory, s.observeOpen, s.observeWrite, s.maxBackups)
	} else {
		checked, e := storepaths.RefuseProtectedDestination(s.path, nil, nil)
		if e != nil {
			return e
		}
		flags := os.O_RDWR | os.O_APPEND
		if checked.Fresh() {
			flags |= os.O_CREATE | os.O_EXCL
		}
		f, err = checked.Root.OpenFile(checked.Name, flags, fileMode)
		if err == nil {
			err = checked.VerifyFile(f)
		}
		err = errors.Join(err, checked.Close())
		if err != nil && f != nil {
			err = errors.Join(err, f.Close())
			f = nil
		}
	}
	if err != nil {
		return fmt.Errorf("logsink: open %s: %w", s.path, err)
	}
	if err := f.Chmod(fileMode); err != nil {
		_ = f.Close()
		return fmt.Errorf("logsink: chmod %s: %w", s.path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("logsink: stat %s: %w", s.path, err)
	}
	s.f = f
	s.size = info.Size()
	if s.captureInventory != nil {
		s.size = 0
	}
	// Seed openedAt from the file's mod time when appending to a pre-existing,
	// non-empty log so age-based rotation reflects the file's real age across
	// process restarts rather than resetting on every open. A freshly created or
	// just-rotated (empty) file starts its clock now.
	if info.Size() > 0 {
		s.openedAt = info.ModTime()
	} else {
		s.openedAt = s.now()
	}
	return nil
}

// Write accepts p, buffers it, and emits every complete line through redaction
// and rotation. It returns len(p) on success: the io.Writer contract is about
// bytes consumed from the caller, not bytes landed on disk (which differ due to
// buffering, redaction, and truncation).
func (s *Sink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, fmt.Errorf("logsink: write to closed sink")
	}

	s.buf = append(s.buf, p...)
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			break
		}
		line := string(s.buf[:i+1]) // include the newline
		s.buf = s.buf[i+1:]
		if err := s.emit(line); err != nil {
			return 0, err
		}
	}

	// Newline-free flood guard: flush all but a carry tail so memory stays
	// bounded while keeping enough context to redact a straddling secret. The
	// cut is backed up so it never lands inside a known exact secret — otherwise
	// a credential straddling the boundary would be split into two chunks and
	// neither redaction pass would match the full value (see SafeSplit). The
	// retained tail (raw) is re-examined with the next write, so an incomplete
	// secret at the very end of the buffer is caught once its remainder arrives.
	if len(s.buf) > forceFlushThreshold {
		cut := s.redactor.SafeSplit(s.buf, len(s.buf)-carryBytes)
		if cut > 0 {
			part := string(s.buf[:cut])
			s.buf = append([]byte(nil), s.buf[cut:]...)
			if err := s.emit(part); err != nil {
				return 0, err
			}
		}
	}
	return len(p), nil
}

// emit redacts one record, truncates it if it alone exceeds maxSize, rotates the
// active file if appending would breach the size or age threshold, and writes it.
func (s *Sink) emit(record string) error {
	red := s.redactor.Redact(record)
	data := []byte(red)

	// A single record must never exceed maxSize, or the retention bound is a lie.
	if int64(len(data)) > s.maxSize {
		data = truncateRecord(data, s.maxSize)
	}

	// Rotate before writing if the active file is non-empty and appending would
	// breach a threshold. The size>0 guard prevents an infinite rotate loop on a
	// fresh file whose first record is at/over the size limit.
	if s.size > 0 {
		overSize := s.size+int64(len(data)) > s.maxSize
		overAge := s.maxAge > 0 && s.now().Sub(s.openedAt) > s.maxAge
		if overSize || overAge {
			if err := s.rotate(); err != nil {
				return err
			}
		}
	}

	if s.observeWrite != nil {
		s.observeWrite(s.path, data)
	}
	n, err := s.f.Write(data)
	s.size += int64(n)
	if err != nil {
		return fmt.Errorf("logsink: write record: %w", err)
	}
	return nil
}

// rotate closes the active file, shifts the retained backups, and reopens a fresh
// active file.
func (s *Sink) rotate() error {
	checked, err := checkLogDestinations(s.path, s.maxBackups)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Close() }()
	if err := s.f.Close(); err != nil {
		return fmt.Errorf("logsink: close before rotate: %w", err)
	}
	// Drop the oldest beyond the retention window.
	if s.maxBackups <= 0 {
		_ = os.Remove(s.path) // keep no history; start fresh
		_ = os.Remove(s.path + GenerationSuffix)
	} else {
		_ = os.Remove(backupPath(s.path, s.maxBackups))
		_ = os.Remove(backupPath(s.path, s.maxBackups) + GenerationSuffix)
		for n := s.maxBackups - 1; n >= 1; n-- {
			from := backupPath(s.path, n)
			to := backupPath(s.path, n+1)
			if _, err := os.Stat(from); err == nil {
				if err := renameGeneration(from, to); err != nil {
					return fmt.Errorf("logsink: shift backup %s: %w", from, err)
				}
			}
		}
		if err := renameGeneration(s.path, backupPath(s.path, 1)); err != nil {
			return fmt.Errorf("logsink: rotate active: %w", err)
		}
	}
	return s.openActive()
}

// Close flushes any buffered partial (unterminated) line through redaction and
// closes the active file. Idempotent.
func (s *Sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var emitErr error
	if len(s.buf) > 0 {
		emitErr = s.emit(string(s.buf))
		s.buf = nil
	}
	closeErr := s.f.Close()
	if emitErr != nil {
		return emitErr
	}
	if closeErr != nil {
		return fmt.Errorf("logsink: close: %w", closeErr)
	}
	return nil
}

// Path returns the active log file path.
func (s *Sink) Path() string { return s.path }

// truncateRecord shortens a redacted record that alone exceeds maxSize so the
// result (content prefix + a "…[truncated N bytes]" marker) is guaranteed
// <= maxSize. The marker length depends on the dropped count, which depends on
// how much we keep, so it converges in a couple of iterations; a degenerate tiny
// maxSize (marker alone larger than the cap) falls back to a hard byte cap.
func truncateRecord(data []byte, maxSize int64) []byte {
	if int64(len(data)) <= maxSize {
		return data
	}
	keep := maxSize
	var marker string
	for i := 0; i < 4; i++ {
		if keep < 0 {
			keep = 0
		}
		if keep > int64(len(data)) {
			keep = int64(len(data))
		}
		dropped := int64(len(data)) - keep
		marker = fmt.Sprintf(truncationMarkerFmt, dropped)
		if keep+int64(len(marker)) <= maxSize || keep == 0 {
			break
		}
		keep = maxSize - int64(len(marker))
	}
	out := make([]byte, 0, keep+int64(len(marker)))
	out = append(out, data[:keep]...)
	out = append(out, marker...)
	// Degenerate cap: if the marker itself pushed us over (tiny maxSize), hard
	// truncate to the bound so the retention guarantee always holds.
	if int64(len(out)) > maxSize {
		out = out[:maxSize]
	}
	return out
}

func backupPath(path string, n int) string {
	return fmt.Sprintf("%s.%d", path, n)
}

// WriteCaptured accepts only collector-rendered, fully sanitized fenced records.
// Unlike the legacy line writer it never truncates an accepted record.
func (s *Sink) WriteCaptured(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("logsink: closed capture")
	}
	if int64(len(data)) > s.maxSize {
		return fmt.Errorf("logsink: capture record exceeds file cap")
	}
	if s.size > 0 && (s.size+int64(len(data)) > s.maxSize || s.maxAge > 0 && s.now().Sub(s.openedAt) > s.maxAge) {
		if err := s.rotate(); err != nil {
			return err
		}
	}
	if s.observeWrite != nil {
		s.observeWrite(s.path, data)
	}
	n, err := s.f.Write(data)
	s.size += int64(n)
	if err == nil && n != len(data) {
		return fmt.Errorf("logsink: short capture write")
	}
	return err
}
func (s *Sink) CaptureRecordLimit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int(min(s.maxSize, 32<<10))
}

// SyncCaptured makes accepted sanitized output durable before the collector's
// completion receipt. Legacy direct sink callers retain their existing Close.
func (s *Sink) SyncCaptured() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return os.ErrClosed
	}
	return s.f.Sync()
}

// checkLogDestinations consumes the generation owner's complete path recipe.
// Generated basename strings are redaction tokens, not additional destinations.
func checkLogDestinations(path string, backups int) (*storepaths.CheckedDestination, error) {
	if backups < 0 {
		backups = DefaultMaxBackups
	}
	var base *storepaths.CheckedDestination
	for _, candidate := range GeneratedPaths(path, backups) {
		if candidate == filepath.Dir(path) || filepath.Dir(path) != "." && filepath.Dir(candidate) == "." {
			continue
		}
		checked, err := storepaths.RefuseProtectedDestination(candidate, nil, nil)
		if err != nil {
			if base != nil {
				_ = base.Close()
			}
			return nil, err
		}
		if candidate == path && base == nil {
			base = checked
		} else {
			_ = checked.Close()
		}
	}
	if base == nil {
		return nil, storepaths.ErrProtectedDestination
	}
	return base, nil
}
