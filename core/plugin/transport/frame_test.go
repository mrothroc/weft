package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close() })
	t.Cleanup(func() { _ = pw.Close() })

	reader := NewReader(pr)
	writer := NewWriter(pw)
	envelopes := []any{
		InitMessage{Type: TypeInit, ProtocolVersion: ProtocolVersion, Capabilities: DefaultHostCapabilities()},
		Request{Type: TypeRequest, Component: "gates", Method: "check", Params: json.RawMessage(`{"n":1}`), RequestID: "r1"},
		Response{Type: TypeResponse, Result: json.RawMessage(`{"ok":true}`), RequestID: "r1"},
	}
	wantTypes := []string{TypeInit, TypeRequest, TypeResponse}

	writeErr := make(chan error, 1)
	go func() {
		for _, env := range envelopes {
			if err := writer.WriteFrame(env); err != nil {
				writeErr <- err
				return
			}
		}
		writeErr <- nil
	}()

	for i, wantType := range wantTypes {
		line, err := reader.ReadFrame()
		if err != nil {
			t.Fatalf("ReadFrame(%d) error = %v", i, err)
		}
		gotType, err := reader.PeekType(line)
		if err != nil {
			t.Fatalf("PeekType(%d) error = %v", i, err)
		}
		if gotType != wantType {
			t.Fatalf("PeekType(%d) = %q, want %q", i, gotType, wantType)
		}

		switch wantType {
		case TypeInit:
			var got InitMessage
			if err := json.Unmarshal(line, &got); err != nil {
				t.Fatalf("decode init: %v", err)
			}
			if got.ProtocolVersion != ProtocolVersion {
				t.Fatalf("ProtocolVersion = %q, want %q", got.ProtocolVersion, ProtocolVersion)
			}
		case TypeRequest:
			var got Request
			if err := json.Unmarshal(line, &got); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			if got.RequestID != "r1" || got.Method != "check" {
				t.Fatalf("request = %#v, want request_id r1 and method check", got)
			}
		case TypeResponse:
			var got Response
			if err := json.Unmarshal(line, &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if got.RequestID != "r1" || string(got.Result) != `{"ok":true}` {
				t.Fatalf("response = %#v, want request_id r1 and ok result", got)
			}
		}
	}

	if err := <-writeErr; err != nil {
		t.Fatalf("WriteFrame() error = %v", err)
	}
}

func TestFramePeekTypeRejectsMalformed(t *testing.T) {
	reader := NewReader(strings.NewReader(""))
	if _, err := reader.PeekType([]byte("not-json")); err == nil {
		t.Fatal("PeekType() error = nil, want non-nil")
	}
}

func TestFrameReaderProgressesPastMalformed(t *testing.T) {
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close() })
	t.Cleanup(func() { _ = pw.Close() })

	reader := NewReader(pr)
	writeErr := make(chan error, 1)
	go func() {
		_, err := pw.Write([]byte("not-json\n{\"type\":\"response\",\"request_id\":\"r1\"}\n"))
		writeErr <- err
	}()

	line, err := reader.ReadFrame()
	if err != nil {
		t.Fatalf("first ReadFrame() error = %v", err)
	}
	if string(line) != "not-json" {
		t.Fatalf("first ReadFrame() = %q, want not-json", line)
	}
	if _, err := reader.PeekType(line); err == nil {
		t.Fatal("PeekType(malformed) error = nil, want non-nil")
	}

	line, err = reader.ReadFrame()
	if err != nil {
		t.Fatalf("second ReadFrame() error = %v", err)
	}
	gotType, err := reader.PeekType(line)
	if err != nil {
		t.Fatalf("PeekType(valid) error = %v", err)
	}
	if gotType != TypeResponse {
		t.Fatalf("PeekType(valid) = %q, want %q", gotType, TypeResponse)
	}
	if err := <-writeErr; err != nil {
		t.Fatalf("pipe write error = %v", err)
	}
}

func TestFrameWriterAppendsNewline(t *testing.T) {
	var buf bytes.Buffer
	err := NewWriter(&buf).WriteFrame(MessageEnvelope{Type: TypeInit})
	if err != nil {
		t.Fatalf("WriteFrame() error = %v", err)
	}
	out := buf.Bytes()
	if !bytes.HasSuffix(out, []byte{'\n'}) {
		t.Fatalf("WriteFrame() = %q, want trailing newline", out)
	}
	if got := bytes.Count(out, []byte{'\n'}); got != 1 {
		t.Fatalf("newline count = %d, want 1", got)
	}
}

func TestFrameWriterWireBytesMatchMarshal(t *testing.T) {
	env := Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "check",
		Params:    json.RawMessage(`"a<b>c&d"`),
		RequestID: "r1",
	}

	want, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	want = append(want, '\n')

	var buf bytes.Buffer
	if err := NewWriter(&buf).WriteFrame(env); err != nil {
		t.Fatalf("WriteFrame() error = %v", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("WriteFrame() = %q, want %q", buf.Bytes(), want)
	}
}

func TestFrameBoundary1MB(t *testing.T) {
	// Preserve delivery below the historical 1 MiB boundary.
	params := json.RawMessage(`"` + strings.Repeat("x", 1024*1024-200) + `"`)
	req := Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "check",
		Params:    params,
		RequestID: "r1",
	}

	var buf bytes.Buffer
	if err := NewWriter(&buf).WriteFrame(req); err != nil {
		t.Fatalf("WriteFrame() error = %v", err)
	}
	if buf.Len() >= 1024*1024 {
		t.Fatalf("frame length = %d, want under 1MB", buf.Len())
	}

	reader := NewReader(&buf)
	line, err := reader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame() error = %v", err)
	}
	var got Request
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if string(got.Params) != string(params) {
		t.Fatalf("Params length = %d, want %d", len(got.Params), len(params))
	}
}

func BenchmarkWriteFrameLarge(b *testing.B) {
	params := json.RawMessage(`"` + strings.Repeat("x", 128*1024) + `"`)
	req := Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "check",
		Params:    params,
		RequestID: "r1",
	}
	writer := NewWriter(io.Discard)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := writer.WriteFrame(req); err != nil {
			b.Fatalf("WriteFrame() error = %v", err)
		}
	}
}

func TestFrameReaderWithBufferAcceptsLargeFrame(t *testing.T) {
	params := json.RawMessage(`"` + strings.Repeat("x", 1536*1024) + `"`)
	req := Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "check",
		Params:    params,
		RequestID: "r1",
	}

	var buf bytes.Buffer
	if err := NewWriter(&buf).WriteFrame(req); err != nil {
		t.Fatalf("WriteFrame() error = %v", err)
	}
	if buf.Len() <= 1024*1024 || buf.Len() >= 2*1024*1024 {
		t.Fatalf("frame length = %d, want between 1MB and 2MB", buf.Len())
	}
	frame := buf.Bytes()

	defaultReader := NewReader(bytes.NewReader(frame))
	if _, err := defaultReader.ReadFrame(); err != nil {
		t.Fatalf("default ReadFrame() error = %v, want nil", err)
	}
	limitedReader := NewReader(bytes.NewReader(frame), WithBuffer(1024*1024))
	_, err := limitedReader.ReadFrame()
	var oversized *FrameSizeError
	if !errors.As(err, &oversized) || oversized.Limit != 1024*1024 {
		t.Fatalf("limited ReadFrame() error = %v, want 1 MiB FrameSizeError", err)
	}

	reader := NewReader(bytes.NewReader(frame), WithBuffer(2*1024*1024))
	line, err := reader.ReadFrame()
	if err != nil {
		t.Fatalf("configured ReadFrame() error = %v", err)
	}
	var got Request
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if string(got.Params) != string(params) {
		t.Fatalf("Params length = %d, want %d", len(got.Params), len(params))
	}
}
