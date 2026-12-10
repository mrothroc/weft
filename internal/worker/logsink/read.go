package logsink

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"wefthq.dev/weft/internal/redaction"
)

type ReadOptions struct {
	AllowLegacy bool
	Source      string
}
type ReadResult struct {
	Data     []byte
	Warnings []string
	Legacy   bool
	HasCrash bool
}
type captureReadFile struct {
	f      *os.File
	offset int64
	legacy bool
}

// ReadTail validates every selected descriptor before returning any bytes. Legacy
// files are never modified. Their original bytes pass through one policy Stream
// across retained rotations before line selection, including PEM context.
func ReadTail(path string, n int, opt ReadOptions) (result ReadResult, err error) {
	if n <= 0 {
		n = 1
	}
	if opt.Source == "all" {
		opt.Source = ""
	}
	if opt.Source != "" && opt.Source != "unknown" && !CaptureSource(opt.Source) {
		return result, errors.New("invalid log source")
	}
	matcher, err := redaction.Environment(os.Environ())
	if err != nil {
		return result, err
	}
	var files []captureReadFile
	defer func() {
		for _, item := range files {
			_ = item.f.Close()
		}
	}()
	linesNeeded := n
	for i := 0; i <= maxTailBackups; i++ {
		name := path
		if i != 0 {
			name = backupPath(path, i)
		}
		f, offset, legacy, e := readCaptureFile(name, "ordinary", opt.AllowLegacy)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return ReadResult{}, e
		}
		files = append(files, captureReadFile{f, offset, legacy})
		result.Legacy = result.Legacy || legacy
		// A marked active tail does not select unrelated legacy backups.
		if !result.Legacy {
			chunk, e := tailOpenedLines(f, offset, linesNeeded)
			if e != nil {
				return ReadResult{}, e
			}
			linesNeeded -= len(chunk)
			if linesNeeded <= 0 {
				break
			}
		}
	}
	if len(files) == 0 {
		return ReadResult{}, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	ordinaryLegacy := result.Legacy
	cf, offset, legacy, e := readCaptureFile(CrashPath(path), "crash", opt.AllowLegacy)
	if e != nil && !os.IsNotExist(e) {
		return ReadResult{}, e
	}
	if cf != nil {
		defer func() { _ = cf.Close() }()
		result.Legacy = result.Legacy || legacy
	}
	// No output can escape before BOTH ordinary and crash admission above.
	var ordinary bytes.Buffer
	if ordinaryLegacy {
		data, e := readLegacyFiles(files, matcher, n, opt.Source)
		if e != nil {
			return ReadResult{}, e
		}
		ordinary.Write(data)
	} else {
		var lines [][]byte
		for _, item := range files {
			part, e := tailOpenedLines(item.f, item.offset, n-len(lines))
			if e != nil {
				return ReadResult{}, e
			}
			lines = append(part, lines...)
			if len(lines) >= n {
				break
			}
		}
		ordinary.Write(FilterSource(bytes.Join(lines, nil), opt.Source))
	}
	out := ordinary.Bytes()
	if cf != nil {
		var crash []byte
		ring := newLineWindow(n, true)
		stream := redaction.NewStream(matcher)
		if legacy {
			stream = redaction.NewStreamWithOptions(matcher, redaction.StreamOptions{Mode: redaction.SharedFragments, Patterns: true})
		}
		if err = streamFile(captureReadFile{cf, offset, legacy}, stream, ring); err != nil {
			return ReadResult{}, err
		}
		for _, part := range stream.Finish() {
			if err = ring.push([]byte(part)); err != nil {
				return ReadResult{}, err
			}
		}
		if err = ring.finish(); err != nil {
			return ReadResult{}, err
		}
		crash = ring.bytes(opt.Source, legacy)
		if len(crash) > 0 {
			result.HasCrash = true
			out = appendCrashSection(out, crash)
		}
	}
	if raw, e := readCaptureReceipt(path + CaptureReceiptSuffix); e == nil {
		var receipt struct {
			Format int    `json:"format"`
			Crash  string `json:"crash"`
		}
		if json.Unmarshal(raw, &receipt) != nil || receipt.Format != 2 || receipt.Crash == "lost" {
			out = append(out, []byte("[diagnostic] | Crash capture unavailable (lost: no completion receipt). |\n")...)
		}
	}
	// Guard actual rendered joins and generated diagnostics, in exact mode.
	guard := redaction.NewStream(matcher)
	var rendered bytes.Buffer
	for _, part := range guard.Push(string(out)) {
		rendered.WriteString(part)
	}
	for _, part := range guard.Finish() {
		rendered.WriteString(part)
	}
	result.Data = rendered.Bytes()
	if result.Legacy {
		result.Warnings = []string{matcher.Replace(LegacyWarning)}
	}
	return result, nil
}

// A line window never retains the complete log. A pathological newline-free
// legacy record is rejected rather than buffered without bound or flushed raw.
type lineWindow struct {
	n       int
	head    bool
	lines   [][]byte
	pending []byte
	size    int
}

func newLineWindow(n int, head bool) *lineWindow { return &lineWindow{n: n, head: head} }
func (w *lineWindow) push(p []byte) error {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		take := len(p)
		if i >= 0 {
			take = i + 1
		}
		if len(w.pending)+take > headReadLineMax {
			return errors.New("worker log line exceeds reader budget")
		}
		w.pending = append(w.pending, p[:take]...)
		p = p[take:]
		if i >= 0 {
			if err := w.finish(); err != nil {
				return err
			}
		}
	}
	return nil
}
func (w *lineWindow) finish() error {
	if len(w.pending) == 0 {
		return nil
	}
	if !w.head || len(w.lines) < w.n {
		w.lines = append(w.lines, w.pending)
		w.size += len(w.pending)
		if len(w.lines) > w.n {
			w.size -= len(w.lines[0])
			w.lines = w.lines[1:]
		}
		if w.size > 32<<20 {
			return errors.New("worker log selection exceeds reader budget")
		}
	}
	w.pending = nil
	return nil
}
func (w *lineWindow) bytes(source string, legacy bool) []byte {
	data := bytes.Join(w.lines, nil)
	if legacy {
		if source != "" && source != "unknown" {
			return nil
		}
		return data
	}
	return FilterSource(data, source)
}
func streamFile(item captureReadFile, stream *redaction.Stream, window *lineWindow) error {
	if _, err := item.f.Seek(item.offset, io.SeekStart); err != nil {
		return err
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := item.f.Read(buf)
		if n > 0 {
			for _, part := range stream.Push(string(buf[:n])) {
				if e := window.push([]byte(part)); e != nil {
					return e
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if window.head && len(window.lines) >= window.n {
			return nil
		}
	}
}

func tailOpenedLines(f *os.File, offset int64, n int) ([][]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	pos := info.Size()
	var buf []byte
	for pos > offset {
		size := int64(tailReadBlock)
		if size > pos-offset {
			size = pos - offset
		}
		pos -= size
		block := make([]byte, size)
		if _, err = f.ReadAt(block, pos); err != nil {
			return nil, err
		}
		buf = append(block, buf...)
		if bytes.Count(buf, []byte{'\n'}) > n {
			break
		}
		if len(buf) > 32<<20 {
			return nil, errors.New("worker log selection exceeds reader budget")
		}
	}
	lines := splitKeepingNewlines(buf)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}

func readCaptureReceipt(path string) ([]byte, error) {
	f, err := openReadNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return nil, err
	}
	if len(raw) > 4096 {
		return nil, nil
	} // Invalid receipt renders the fixed lost warning.
	return raw, nil
}

// Provenance travels alongside records, never through the mutable payload. Mixed
// selections preserve verified source labels while legacy label-looking text is
// still unknown. Literal context spans adjacent files with the same provenance.
// Pattern state survives a verified generation boundary.
func readLegacyFiles(files []captureReadFile, matcher *redaction.Matcher, n int, source string) ([]byte, error) {
	type record struct {
		source  string
		newline bool
	}
	type line struct {
		source string
		data   []byte
	}
	var pending []record
	var lines []line
	total := 0
	var stream *redaction.Stream
	var policy redaction.PatternPolicy
	var previousLegacy bool
	emit := func(parts []string) error {
		for _, part := range parts {
			if len(pending) == 0 {
				return errors.New("worker log record accounting invalid")
			}
			meta := pending[0]
			pending = pending[1:]
			if meta.newline {
				part = strings.TrimSuffix(part, "\n") + "\n"
			}
			if meta.source != "unknown" {
				part = "[" + meta.source + "] | " + strings.TrimSuffix(part, "\n") + " |\n"
			}
			data := []byte(part)
			lines = append(lines, line{meta.source, data})
			total += len(data)
			if len(lines) > n {
				total -= len(lines[0].data)
				lines = lines[1:]
			}
			if total > 32<<20 {
				return errors.New("worker log selection exceeds reader budget")
			}
		}
		return nil
	}
	for i := len(files) - 1; i >= 0; i-- {
		item := files[i]
		if stream == nil || item.legacy != previousLegacy {
			if stream != nil {
				if err := emit(stream.Finish()); err != nil {
					return nil, err
				}
			}
			mode := redaction.Exact
			if item.legacy {
				mode = redaction.SharedFragments
			}
			stream = redaction.NewStreamWithOptions(matcher, redaction.StreamOptions{Mode: mode, PolicyRecords: true, PolicyLines: true})
			stream.UsePatternPolicy(&policy)
			previousLegacy = item.legacy
		}
		if _, err := item.f.Seek(item.offset, io.SeekStart); err != nil {
			return nil, err
		}
		scan := bufio.NewScanner(item.f)
		scan.Buffer(make([]byte, 64<<10), headReadLineMax)
		scan.Split(func(data []byte, atEOF bool) (int, []byte, error) {
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				return i + 1, data[:i+1], nil
			}
			if atEOF && len(data) > 0 {
				return len(data), data, nil
			}
			return 0, nil, nil
		})
		for scan.Scan() {
			raw := string(scan.Bytes())
			meta := record{source: "unknown", newline: strings.HasSuffix(raw, "\n")}
			if !item.legacy {
				for _, candidate := range []string{"stdout", "stderr", "slog", "engine.stdout", "engine.stderr", "plugin", "crash", "diagnostic"} {
					prefix := "[" + candidate + "] | "
					if strings.HasPrefix(raw, prefix) && strings.HasSuffix(raw, " |\n") {
						meta.source = candidate
						raw = strings.TrimSuffix(strings.TrimPrefix(raw, prefix), " |\n") + "\n"
						break
					}
				}
			}
			pending = append(pending, meta)
			if err := emit(stream.Push(raw)); err != nil {
				return nil, err
			}
		}
		if err := scan.Err(); err != nil {
			return nil, err
		}
	}
	if err := emit(stream.Finish()); err != nil {
		return nil, err
	}
	if len(pending) != 0 {
		return nil, errors.New("worker log record accounting incomplete")
	}
	var out bytes.Buffer
	for _, line := range lines {
		if source == "" || source == line.source {
			out.Write(line.data)
		}
	}
	return out.Bytes(), nil
}

// ReadDisplayValue sanitizes a raw identity/path before quoting or decoration.
// Generated display fields are owned by the renderer.
func ReadDisplayValue(value string) string {
	matcher, err := redaction.Environment(os.Environ())
	if err != nil {
		return redaction.DiagnosticUnavailable
	}
	return matcher.ReplaceWithPolicy(value)
}

// SafeReadError preserves closed typed refusals and never exposes an underlying
// filesystem/decoder error without the reader's final display guard.
func SafeReadError(err error) error {
	if err == nil {
		return nil
	}
	var legacy *LegacyWorkerLogError
	if errors.As(err, &legacy) {
		return legacy
	}
	var unsafe *redaction.UnsafeSecretError
	if errors.As(err, &unsafe) {
		return unsafe
	}
	var generated *redaction.UnsafeGeneratedOutputError
	if errors.As(err, &generated) {
		return generated
	}
	var identity *CaptureFileIdentityError
	if errors.As(err, &identity) {
		return identity
	}
	if _, admissionErr := redaction.Environment(os.Environ()); admissionErr != nil {
		return admissionErr
	}
	return errors.New(ReadDisplayValue(err.Error()))
}
