package transport

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"unicode/utf16"
	"unicode/utf8"
)

// DefaultMaxFrameBytes bounds encoded JSON, excluding its LF or CRLF terminator.
// Both sides of the plugin stdio link use this default.
const DefaultMaxFrameBytes = 16 << 20

const frameReadBufferBytes = 32 << 10

// FrameSizeError describes one discarded oversized line. ReadFrame has consumed
// the entire line; calling it again reads the next frame on the same stream.
// Correlated is true only for an unambiguous root-level type and request_id.
type FrameSizeError struct {
	Limit      int
	Observed   int64
	Type       string
	RequestID  string
	Correlated bool
}

func (e *FrameSizeError) Error() string {
	return fmt.Sprintf("plugin frame exceeds %d-byte size limit (observed %d bytes)", e.Limit, e.Observed)
}

// ErrorCode distinguishes a frame-size refusal from a plugin process crash.
func (e *FrameSizeError) ErrorCode() string { return ProtocolCodeFrameTooLarge }

// Reader reads newline-delimited JSON frames from an input stream.
type Reader struct {
	r                 *bufio.Reader
	max               int
	requireTerminator bool
	terminal          error
}

type readerConfig struct {
	bufferMax         int
	requireTerminator bool
}

// ReaderOption configures a frame Reader.
type ReaderOption func(*readerConfig)

// WithBuffer sets the maximum encoded frame size, excluding its line terminator.
// Non-positive values retain DefaultMaxFrameBytes.
func WithBuffer(max int) ReaderOption {
	return func(cfg *readerConfig) {
		if max > 0 {
			cfg.bufferMax = max
		}
	}
}

// WithRequiredTerminator discards a final unterminated frame and returns the
// underlying read error. An oversized frame still produces a FrameSizeError.
func WithRequiredTerminator() ReaderOption {
	return func(cfg *readerConfig) { cfg.requireTerminator = true }
}

// NewReader creates a bounded frame reader using DefaultMaxFrameBytes by default.
func NewReader(r io.Reader, opts ...ReaderOption) *Reader {
	cfg := readerConfig{bufferMax: DefaultMaxFrameBytes}
	for _, opt := range opts {
		opt(&cfg)
	}
	return &Reader{
		r:                 bufio.NewReaderSize(r, frameReadBufferBytes),
		max:               cfg.bufferMax,
		requireTerminator: cfg.requireTerminator,
	}
}

// ReadFrame returns the next newline-delimited frame. Oversized lines are
// drained with bounded storage and return a recoverable *FrameSizeError.
func (r *Reader) ReadFrame() ([]byte, error) {
	if r.terminal != nil {
		return nil, r.terminal
	}
	var out []byte
	var inspect *envelopeInspector
	var observed int64
	consume := func(part []byte) {
		observed += int64(len(part))
		if inspect == nil && observed <= int64(r.max) {
			out = append(out, part...)
			return
		}
		if inspect == nil {
			inspect = newEnvelopeInspector(r.max)
			inspect.feed(out)
			out = nil
		}
		inspect.feed(part)
	}
	// Delay one byte so CRLF split across ReadSlice fragments counts correctly.
	var last [1]byte
	haveLast := false
	for {
		part, err := r.r.ReadSlice('\n')
		if err == nil {
			part = part[:len(part)-1]
		}
		if len(part) > 0 {
			if haveLast {
				consume(last[:])
			}
			consume(part[:len(part)-1])
			last[0], haveLast = part[len(part)-1], true
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			r.terminal = err
		}
		if haveLast && last[0] != '\r' {
			consume(last[:])
		}
		if inspect != nil {
			typ, id, correlated := inspect.finish()
			return nil, &FrameSizeError{Limit: r.max, Observed: observed, Type: typ, RequestID: id, Correlated: correlated}
		}
		if err != nil && (r.requireTerminator || !haveLast && observed == 0) {
			return nil, err
		}
		return out, nil
	}
}

// envelopeInspector validates structure while retaining only root routing
// strings. It never materializes opaque JSON strings, keys, or scalar tokens.
// State is bounded by the reader limit plus encoding/json's nesting limit.
type envelopeInspector struct {
	max               int
	stack             []byte
	invalid, done     bool
	token, field      byte
	key, capture      bool
	text              []byte
	seenType, seenID  bool
	typ, id           string
	escape, hexDigits byte
	hex, high         uint16
	utf               [utf8.UTFMax]byte
	utfN              int
	literal           string
	literalIndex      int
	number            byte
}

func newEnvelopeInspector(max int) *envelopeInspector { return &envelopeInspector{max: max} }

func (s *envelopeInspector) feed(part []byte) {
	for _, c := range part {
		if s.invalid {
			return
		}
		s.byte(c)
	}
}

func (s *envelopeInspector) finish() (string, string, bool) {
	if s.token == 'n' && s.numberComplete() {
		s.token = 0
		s.valueDone()
	}
	if s.invalid || !s.done || s.token != 0 || s.typ == "" || s.id == "" {
		return "", "", false
	}
	return s.typ, s.id, true
}

func (s *envelopeInspector) byte(c byte) {
	switch s.token {
	case '"':
		s.stringByte(c)
		return
	case 'l':
		if c != s.literal[s.literalIndex] {
			s.invalid = true
			return
		}
		s.literalIndex++
		if s.literalIndex == len(s.literal) {
			s.token = 0
			s.valueDone()
		}
		return
	case 'n':
		if s.numberByte(c) {
			return
		}
		if !s.numberComplete() {
			s.invalid = true
			return
		}
		s.token = 0
		s.valueDone()
	}
	if c == ' ' || c == '\t' || c == '\r' {
		return
	}
	if s.done {
		s.invalid = true
		return
	}
	if len(s.stack) == 0 {
		// Only a root object can carry envelope routing fields.
		if c != '{' {
			s.invalid = true
			return
		}
		s.stack = append(s.stack, 'o')
		return
	}
	i := len(s.stack) - 1
	switch s.stack[i] {
	case 'o', 'k': // first object key (or end), required key after comma
		if c == '}' && s.stack[i] == 'o' {
			s.closeContainer()
		} else if c == '"' {
			s.startString(true)
		} else {
			s.invalid = true
		}
	case ':':
		if c != ':' {
			s.invalid = true
		} else {
			s.stack[i] = 'v'
		}
	case '}', ']': // comma or matching close after a completed value
		switch c {
		case s.stack[i]:
			s.closeContainer()
		case ',':
			if s.stack[i] == '}' {
				s.stack[i] = 'k'
			} else {
				s.stack[i] = 'w'
			}
		default:
			s.invalid = true
		}
	case 'a': // first array value, or empty array
		if c == ']' {
			s.closeContainer()
			return
		}
		s.startValue(c)
	case 'v', 'w':
		s.startValue(c)
	}
}

func (s *envelopeInspector) startValue(c byte) {
	if len(s.stack) == 1 && s.field != 0 && c != '"' {
		s.invalid = true
		return
	}
	switch c {
	case '{', '[':
		if len(s.stack) == 10000 {
			s.invalid = true
			return
		}
		state := byte('o')
		if c == '[' {
			state = 'a'
		}
		s.stack = append(s.stack, state)
	case '"':
		s.startString(false)
	case 't', 'f', 'n':
		switch c {
		case 't':
			s.literal = "true"
		case 'f':
			s.literal = "false"
		case 'n':
			s.literal = "null"
		}
		s.literalIndex, s.token = 1, 'l'
	default:
		s.token, s.number = 'n', 0
		if !s.numberByte(c) {
			s.invalid = true
		}
	}
}

func (s *envelopeInspector) closeContainer() {
	s.stack = s.stack[:len(s.stack)-1]
	s.valueDone()
}

func (s *envelopeInspector) valueDone() {
	if len(s.stack) == 0 {
		s.done = true
		return
	}
	i := len(s.stack) - 1
	if s.stack[i] == 'v' {
		s.stack[i] = '}'
	} else {
		s.stack[i] = ']'
	}
}

func (s *envelopeInspector) numberComplete() bool {
	return s.number == '0' || s.number == 'i' || s.number == 'f' || s.number == 'e'
}

// numberByte consumes one number character. A non-number byte is reprocessed
// by the structural parser, which refuses anything other than a legal delimiter.
func (s *envelopeInspector) numberByte(c byte) bool {
	next := byte(0)
	switch {
	case c == '-' && s.number == 0:
		next = '-'
	case c == '0' && (s.number == 0 || s.number == '-'):
		next = '0'
	case c >= '1' && c <= '9' && (s.number == 0 || s.number == '-'):
		next = 'i'
	case c >= '0' && c <= '9':
		switch s.number {
		case 'i':
			next = 'i'
		case '.', 'f':
			next = 'f'
		case 'E', '+', 'e':
			next = 'e'
		}
	case c == '.' && (s.number == '0' || s.number == 'i'):
		next = '.'
	case (c == 'e' || c == 'E') && (s.number == '0' || s.number == 'i' || s.number == 'f'):
		next = 'E'
	case (c == '+' || c == '-') && s.number == 'E':
		next = '+'
	}
	if next != 0 {
		s.number = next
		return true
	}
	return false
}

func (s *envelopeInspector) startString(key bool) {
	s.token, s.key = '"', key
	s.capture = len(s.stack) == 1 && (key || s.field != 0)
	s.text = s.text[:0]
	s.escape, s.hexDigits, s.hex, s.high, s.utfN = 0, 0, 0, 0, 0
}

func (s *envelopeInspector) emit(r rune) {
	if !s.capture {
		return
	}
	limit := s.max
	if s.key {
		limit = len("request_id")
	}
	if len(s.text)+utf8.RuneLen(r) > limit {
		s.capture = false
		if s.key {
			s.text = nil // an unrecognized key is not a routing field
		} else {
			s.invalid = true
		}
		return
	}
	s.text = utf8.AppendRune(s.text, r)
}

func (s *envelopeInspector) flushSurrogate() {
	if s.high != 0 {
		s.high = 0
		s.emit(utf8.RuneError)
	}
}

func (s *envelopeInspector) unicodeEscape() {
	r := rune(s.hex)
	if s.high != 0 && r >= 0xdc00 && r <= 0xdfff {
		s.emit(utf16.DecodeRune(rune(s.high), r))
		s.high = 0
		return
	}
	s.flushSurrogate()
	if r >= 0xd800 && r <= 0xdbff {
		s.high = s.hex
	} else if utf16.IsSurrogate(r) {
		s.emit(utf8.RuneError)
	} else {
		s.emit(r)
	}
}

func (s *envelopeInspector) stringByte(c byte) {
	if s.escape == 'u' {
		var digit byte
		switch {
		case c >= '0' && c <= '9':
			digit = c - '0'
		case c >= 'a' && c <= 'f':
			digit = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			digit = c - 'A' + 10
		default:
			s.invalid = true
			return
		}
		s.hex = s.hex<<4 | uint16(digit)
		s.hexDigits++
		if s.hexDigits == 4 {
			s.escape = 0
			s.unicodeEscape()
		}
		return
	}
	if s.escape == '\\' {
		s.escape = 0
		if c == 'u' {
			s.escape, s.hexDigits, s.hex = 'u', 0, 0
			return
		}
		s.flushSurrogate()
		switch c {
		case '"', '\\', '/':
			s.emit(rune(c))
		case 'b':
			s.emit('\b')
		case 'f':
			s.emit('\f')
		case 'n':
			s.emit('\n')
		case 'r':
			s.emit('\r')
		case 't':
			s.emit('\t')
		default:
			s.invalid = true
		}
		return
	}
	if s.utfN != 0 || c >= utf8.RuneSelf {
		s.utf[s.utfN] = c
		s.utfN++
		if utf8.FullRune(s.utf[:s.utfN]) {
			r, n := utf8.DecodeRune(s.utf[:s.utfN])
			if r == utf8.RuneError && n == 1 {
				s.invalid = true
				return
			}
			s.flushSurrogate()
			s.emit(r)
			s.utfN = 0
		}
		return
	}
	switch {
	case c == '\\':
		s.escape = '\\'
	case c == '"':
		s.flushSurrogate()
		s.endString()
	case c < 0x20:
		s.invalid = true
	default:
		s.flushSurrogate()
		s.emit(rune(c))
	}
}

func (s *envelopeInspector) endString() {
	s.token = 0
	if s.key {
		if len(s.stack) == 1 {
			s.field = 0
			switch string(s.text) {
			case "type":
				s.field, s.invalid, s.seenType = 't', s.seenType, true
			case "request_id":
				s.field, s.invalid, s.seenID = 'i', s.seenID, true
			}
		}
		s.stack[len(s.stack)-1] = ':'
		return
	}
	if len(s.stack) == 1 {
		switch s.field {
		case 't':
			s.typ = string(s.text)
		case 'i':
			s.id = string(s.text)
		}
	}
	s.valueDone()
}

// PeekType unmarshals the envelope header and returns its type.
func (r *Reader) PeekType(line []byte) (string, error) {
	var env MessageEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return "", err
	}
	return env.Type, nil
}

// Writer writes newline-delimited JSON frames to an output stream.
type Writer struct {
	w io.Writer
}

// NewWriter creates a frame writer.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w}
}

// WriteFrame encodes v as a newline-terminated JSON frame in a single pass.
func (w *Writer) WriteFrame(v any) error {
	enc := json.NewEncoder(w.w)
	// json.Marshal escaped HTML by default; keep Encoder's default for wire-byte equivalence.
	enc.SetEscapeHTML(true)
	return enc.Encode(v)
}
