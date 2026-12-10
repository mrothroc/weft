package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

func TestFrameReaderDefaultDeliversTwoMiB(t *testing.T) {
	frame := `{"type":"response","result":"` + strings.Repeat("x", 2<<20) + `","request_id":"large"}`
	r := NewReader(strings.NewReader(frame + "\n{}\n"))
	got, err := r.ReadFrame()
	if err != nil {
		t.Fatalf("2 MiB response rejected: %v", err)
	}
	if string(got) != frame {
		t.Fatal("2 MiB response changed")
	}
	if next, err := r.ReadFrame(); err != nil || string(next) != "{}" {
		t.Fatalf("next frame = %q, %v; want {}, nil", next, err)
	}
}

func TestFrameReaderRecoversAfterOversize(t *testing.T) {
	frame := `{"type":"response","result":"` + strings.Repeat("x", 512) + `","request_id":"large"}`
	r := NewReader(strings.NewReader(frame+"\n{}\n"), WithBuffer(128))
	_, err := r.ReadFrame()
	var coded interface{ ErrorCode() string }
	if !errors.As(err, &coded) || coded.ErrorCode() != "FRAME_TOO_LARGE" {
		t.Errorf("oversize code = %v; want typed FRAME_TOO_LARGE", err)
	}
	if next, err := r.ReadFrame(); err != nil || string(next) != "{}" {
		t.Fatalf("after oversized line: next frame = %q, %v; want {}, nil", next, err)
	}
}

func requireFrameSizeError(t *testing.T, err error, limit int, size int64) *FrameSizeError {
	t.Helper()
	var oversized *FrameSizeError
	if !errors.As(err, &oversized) {
		t.Fatalf("error = %v; want *FrameSizeError", err)
	}
	if oversized.Limit != limit || oversized.Observed != size || oversized.ErrorCode() != "FRAME_TOO_LARGE" {
		t.Fatalf("size error = %+v; want limit=%d, observed=%d, FRAME_TOO_LARGE", oversized, limit, size)
	}
	if !strings.Contains(err.Error(), fmt.Sprint(limit)) || strings.Contains(err.Error(), "private-payload") {
		t.Fatalf("size diagnostic must name limit without payload: %v", err)
	}
	return oversized
}

func TestFrameReaderLimitsAndTerminators(t *testing.T) {
	for _, limit := range []int{1, 128, 32768, 32769, DefaultMaxFrameBytes} {
		for _, delta := range []int{-1, 0, 1} {
			for _, ending := range []string{"\n", "\r\n", ""} {
				t.Run(fmt.Sprintf("limit=%d/delta=%d/ending=%q", limit, delta, ending), func(t *testing.T) {
					frame := strings.Repeat("x", limit+delta)
					r := NewReader(strings.NewReader(frame+ending), WithBuffer(limit))
					got, err := r.ReadFrame()
					if delta > 0 {
						large := requireFrameSizeError(t, err, limit, int64(len(frame)))
						if large.Correlated {
							t.Fatal("non-JSON boundary frame was attributed to a request")
						}
					} else if frame == "" && ending == "" {
						if !errors.Is(err, io.EOF) {
							t.Fatalf("empty input: %v", err)
						}
					} else if err != nil || string(got) != frame {
						t.Fatalf("boundary frame length=%d, err=%v; want %d, nil", len(got), err, len(frame))
					}
					if _, err := r.ReadFrame(); !errors.Is(err, io.EOF) {
						t.Fatalf("after final line: %v; want EOF", err)
					}
				})
			}
		}
	}
}

func TestFrameReaderWithRequiredTerminator(t *testing.T) {
	const limit = 8
	const final = `{"a":1}`
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "EOF", err: io.EOF},
		{name: "read_error", err: errors.New("synthetic read failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := func(frame string) io.Reader {
				return io.MultiReader(strings.NewReader(frame), iotest.ErrReader(tc.err))
			}
			t.Run("required", func(t *testing.T) {
				r := NewReader(input("{}\n"+final), WithBuffer(limit), WithRequiredTerminator())
				if frame, err := r.ReadFrame(); string(frame) != "{}" || err != nil {
					t.Fatalf("terminated frame = %q, %v; want {}, nil", frame, err)
				}
				if frame, err := r.ReadFrame(); frame != nil || err != tc.err {
					t.Fatalf("unterminated frame = %q, %v; want no frame and %v", frame, err, tc.err)
				}
			})
			t.Run("default", func(t *testing.T) {
				r := NewReader(input(final), WithBuffer(limit))
				if frame, err := r.ReadFrame(); string(frame) != final || err != nil {
					t.Fatalf("unterminated frame = %q, %v; want %q, nil", frame, err, final)
				}
				if frame, err := r.ReadFrame(); frame != nil || err != tc.err {
					t.Fatalf("after final frame = %q, %v; want no frame and %v", frame, err, tc.err)
				}
			})
			t.Run("oversized", func(t *testing.T) {
				const oversized = `{"pad":true}`
				r := NewReader(input(oversized), WithBuffer(limit), WithRequiredTerminator())
				frame, err := r.ReadFrame()
				_ = requireFrameSizeError(t, err, limit, int64(len(oversized)))
				if frame != nil {
					t.Fatalf("oversized frame was delivered: %q", frame)
				}
				if frame, err := r.ReadFrame(); frame != nil || err != tc.err {
					t.Fatalf("after oversized frame = %q, %v; want no frame and %v", frame, err, tc.err)
				}
			})
		})
	}
}

func TestFrameReaderOversizeCorrelation(t *testing.T) {
	const limit = 128
	pad := strings.Repeat("private-payload", 40)
	for _, tc := range []struct {
		name, envelope, id string
		correlated         bool
	}{
		{"trailing_id", `{"result":"PAD","type":"response","request_id":"r1"}`, "r1", true},
		{"leading_id", `{"request_id":"r1","type":"response","result":"PAD"}`, "r1", true},
		{"nested_ids", `{"result":[{"request_id":"fake","type":"request"},[null,true,false,{},[],-0,1.25e+2,1E-2]],"padding":"PAD","type":"response","request_id":"real"}`, "real", true},
		{"escaped", `{"result":"PAD\\\"},request_id:fake","ty\u0070e":"respon\u0073e","request_\u0069d":"a\"b\\c\/\b\f\n\r\t\uD83D\uDE00é"}`, "a\"b\\c/\b\f\n\r\t😀é", true},
		{"surrogate_replacement", `{"result":"PAD","type":"response","request_id":"\uD800x\uDC00\uD800\u0041"}`, "�x��A", true},
		{"surrogate_then_escape", `{"result":"PAD","type":"response","request_id":"\uD800\n\uD800\uD800\uDC00"}`, "�\n�𐀀", true},
		{"huge_key", `{"PAD":false,"type":"response","request_id":"r1"}`, "r1", true},
		{"request", `{"params":"PAD","type":"request","request_id":"r1"}`, "r1", true},
		{"progress", `{"message":"PAD","type":"progress","request_id":"r1"}`, "r1", true},
		{"duplicate_id", `{"result":"PAD","type":"response","request_id":"r1","request_id":"r1"}`, "", false},
		{"duplicate_type", `{"result":"PAD","type":"response","request_id":"r1","type":"response"}`, "", false},
		{"escaped_duplicate", `{"result":"PAD","type":"response","request_id":"r1","request_\u0069d":"other"}`, "", false},
		{"missing_id", `{"result":"PAD","type":"response"}`, "", false},
		{"missing_type", `{"result":"PAD","request_id":"r1"}`, "", false},
		{"empty_id", `{"result":"PAD","type":"response","request_id":""}`, "", false},
		{"id_number", `{"result":"PAD","type":"response","request_id":4}`, "", false},
		{"type_object", `{"result":"PAD","type":{},"request_id":"r1"}`, "", false},
		{"id_over_bound", `{"request_id":"PAD","type":"response"}`, "", false},
		{"not_object", `["PAD",{"type":"response","request_id":"r1"}]`, "", false},
		{"trailing_value", `{"result":"PAD","type":"response","request_id":"r1"}true`, "", false},
		{"truncated", `{"result":"PAD","type":"response","request_id":"r1"`, "", false},
		{"bad_escape", `{"result":"PAD\z","type":"response","request_id":"r1"}`, "", false},
		{"bad_hex", `{"result":"PAD\u00xz","type":"response","request_id":"r1"}`, "", false},
		{"bad_literal", `{"result":["PAD",truX],"type":"response","request_id":"r1"}`, "", false},
		{"bad_number", `{"result":["PAD",1e+],"type":"response","request_id":"r1"}`, "", false},
		{"leading_zero", `{"result":["PAD",01],"type":"response","request_id":"r1"}`, "", false},
		{"array_comma", `{"result":["PAD",],"type":"response","request_id":"r1"}`, "", false},
		{"object_comma", `{"result":"PAD","type":"response","request_id":"r1",}`, "", false},
		{"missing_colon", `{"result":"PAD","type" "response","request_id":"r1"}`, "", false},
		{"missing_comma", `{"result":"PAD" "type":"response","request_id":"r1"}`, "", false},
		{"mismatched_close", `{"result":["PAD"},"type":"response","request_id":"r1"}`, "", false},
		{"raw_control", "{\"result\":\"PAD\t\",\"type\":\"response\",\"request_id\":\"r1\"}", "", false},
		{"invalid_utf8", "{\"result\":\"PAD\xff\",\"type\":\"response\",\"request_id\":\"r1\"}", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := strings.ReplaceAll(tc.envelope, "PAD", pad)
			r := NewReader(strings.NewReader(frame+"\n{}\n"), WithBuffer(limit))
			_, err := r.ReadFrame()
			large := requireFrameSizeError(t, err, limit, int64(len(frame)))
			if large.Correlated != tc.correlated || large.RequestID != tc.id {
				t.Fatalf("correlation = %t, id=%q; want %t, %q", large.Correlated, large.RequestID, tc.correlated, tc.id)
			}
			if tc.correlated && (!json.Valid([]byte(frame)) || large.Type == "") {
				t.Fatal("correlated fixture must be valid JSON with type")
			}
			if next, err := r.ReadFrame(); err != nil || string(next) != "{}" {
				t.Fatalf("next frame = %q, %v", next, err)
			}
		})
	}
}

func TestFrameReaderConsecutiveOversizeAndEOF(t *testing.T) {
	frame := `{"result":"` + strings.Repeat("x", 512) + `","type":"response","request_id":"r"}`
	r := NewReader(strings.NewReader(frame+"\r\n"+frame), WithBuffer(128))
	for i := 0; i < 2; i++ {
		_, err := r.ReadFrame()
		large := requireFrameSizeError(t, err, 128, int64(len(frame)))
		if !large.Correlated || large.RequestID != "r" {
			t.Fatalf("frame %d lost correlation", i)
		}
	}
	if _, err := r.ReadFrame(); !errors.Is(err, io.EOF) {
		t.Fatalf("after oversized final line: %v", err)
	}
}

func TestFrameReaderProductionOverflow(t *testing.T) {
	frame := `{"result":"` + strings.Repeat("x", DefaultMaxFrameBytes) + `","type":"response","request_id":"r"}`
	r := NewReader(strings.NewReader(frame + "\n{}\n"))
	_, err := r.ReadFrame()
	large := requireFrameSizeError(t, err, DefaultMaxFrameBytes, int64(len(frame)))
	if !large.Correlated || large.RequestID != "r" {
		t.Fatal("lost ID after production-size payload")
	}
	if next, err := r.ReadFrame(); err != nil || string(next) != "{}" {
		t.Fatalf("next frame = %q, %v", next, err)
	}
}

func TestFrameInspectorChunkSplitsAndDepth(t *testing.T) {
	frame := []byte(`{"result":["a\\\"b",false,null,-12.34e-5],"ty\u0070e":"response","request_id":"\uD83D\uDE00é"}`)
	for split := 0; split <= len(frame); split++ {
		inspect := newEnvelopeInspector(128)
		inspect.feed(frame[:split])
		inspect.feed(frame[split:])
		if typ, id, ok := inspect.finish(); !ok || typ != "response" || id != "😀é" {
			t.Fatalf("split %d: type=%q, id=%q, correlated=%t", split, typ, id, ok)
		}
	}
	for _, depth := range []int{9999, 10000} {
		frame := `{"result":` + strings.Repeat("[", depth) + `0` + strings.Repeat("]", depth) + `,"type":"response","request_id":"r"}`
		r := NewReader(strings.NewReader(frame), WithBuffer(128))
		_, err := r.ReadFrame()
		large := requireFrameSizeError(t, err, 128, int64(len(frame)))
		if large.Correlated != (depth == 9999) {
			t.Fatalf("depth including root=%d: correlated=%t", depth+1, large.Correlated)
		}
	}
}

func TestFrameInspectorDiscardStorageBound(t *testing.T) {
	for _, prefix := range []string{`{"result":"`, `{"`} {
		inspect := newEnvelopeInspector(128)
		inspect.feed([]byte(prefix))
		chunk := bytes.Repeat([]byte("x"), 32768)
		for i := 0; i < 1024; i++ {
			inspect.feed(chunk)
			if len(inspect.text) > 128 || len(inspect.stack) > 10000 {
				t.Fatal("discarded string/key accumulated in inspector")
			}
		}
		ending := `","type":"response","request_id":"r"}`
		if prefix == `{"` {
			ending = `":0,"type":"response","request_id":"r"}`
		}
		inspect.feed([]byte(ending))
		if _, id, ok := inspect.finish(); !ok || id != "r" {
			t.Fatal("discarding huge value/key lost envelope")
		}
	}
}

func TestFrameInspectorJSONGrammar(t *testing.T) {
	for _, payload := range []string{
		`true`, `false`, `null`, `0`, `-0`, `12`, `-12`, `0.1`, `-0.1`, `1e0`, `1E+2`, `1e-2`, `1.25e-2`,
		`""`, `"é😀\u0000\uD83D\uDE00\uD800\uDFFF\"\\\/\b\f\n\r\t"`,
		`[]`, `{}`, `[{},[],[true,false,null,1,2.3],{"":0,"request_id":"fake"}]`,
	} {
		t.Run(payload, func(t *testing.T) {
			frame := []byte(`{"result":` + payload + `,"type":"response","request_id":"r"}`)
			inspect := newEnvelopeInspector(128)
			for _, c := range frame {
				inspect.feed([]byte{c})
			}
			if typ, id, ok := inspect.finish(); !ok || typ != "response" || id != "r" {
				t.Fatalf("valid payload refused: %q, %q, %t", typ, id, ok)
			}
		})
	}
	for _, payload := range []string{`-`, `1.`, `1e`, `1e-`, `+1`, `00`, `-.1`, `.1`, `tru`, `nul`, `False`, `[}`, `{"x",0}`, `[,]`, `{"":}`, `"\u000"`, `"\uD800\x"`} {
		frame := []byte(`{"result":` + payload + `,"type":"response","request_id":"r"}`)
		inspect := newEnvelopeInspector(128)
		inspect.feed(frame)
		if _, _, ok := inspect.finish(); ok {
			t.Errorf("invalid payload correlated: %s", payload)
		}
	}
}

func TestFrameInspectorMatchesJSONDecoder(t *testing.T) {
	// Deterministic mutations cover rejection states without a fuzz runner that
	// might write a failure corpus into the checkout.
	seed := []byte(`{"result":[{"request_id":"fake"},"a\\\"b",true,false,null,-1.2e+3],"type":"response","request_id":"real"}`)
	for at := range seed {
		for c := 0; c < 128; c++ {
			frame := bytes.Clone(seed)
			frame[at] = byte(c)
			inspect := newEnvelopeInspector(128)
			inspect.feed(frame)
			typ, id, ok := inspect.finish()
			if !ok {
				continue
			}
			var decoded map[string]json.RawMessage
			if err := json.Unmarshal(frame, &decoded); err != nil {
				t.Fatalf("mutation at %d byte %d correlated invalid JSON: %v", at, c, err)
			}
			var wantType, wantID string
			if err := json.Unmarshal(decoded["type"], &wantType); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(decoded["request_id"], &wantID); err != nil {
				t.Fatal(err)
			}
			if typ != wantType || id != wantID {
				t.Fatalf("mutation at %d: got %q/%q, want %q/%q", at, typ, id, wantType, wantID)
			}
		}
	}
}

func TestFrameReaderFragmentedInputAndReadError(t *testing.T) {
	for _, tail := range []string{"\n", "\r\n", ""} {
		frame := `{"result":"` + strings.Repeat("x", 32740) + `","type":"response","request_id":"\uD83D\uDE00é"}`
		r := NewReader(iotest.OneByteReader(strings.NewReader(frame+tail)), WithBuffer(128))
		_, err := r.ReadFrame()
		large := requireFrameSizeError(t, err, 128, int64(len(frame)))
		if !large.Correlated || large.RequestID != "😀é" {
			t.Fatal("fragmented routing metadata lost")
		}
	}
	wantErr := errors.New("synthetic read failure")
	r := NewReader(io.MultiReader(strings.NewReader(strings.Repeat("x", 256)), iotest.ErrReader(wantErr)), WithBuffer(128))
	_, err := r.ReadFrame()
	large := requireFrameSizeError(t, err, 128, 256)
	if large.Correlated {
		t.Fatal("non-JSON frame preceding read failure was attributed to a request")
	}
	if _, err := r.ReadFrame(); !errors.Is(err, wantErr) {
		t.Fatalf("terminal read error lost after size refusal: %v", err)
	}
	for _, limit := range []int{0, -1} {
		r := NewReader(strings.NewReader("{}\n"), WithBuffer(limit))
		if r.max != DefaultMaxFrameBytes {
			t.Fatalf("non-positive override changed default: %d", r.max)
		}
	}
}

func TestFrameReaderEscapedMetadataBound(t *testing.T) {
	for _, length := range []int{128, 129} {
		frame := `{"type":"response","request_id":"` + strings.Repeat(`\u0061`, length) + `"}`
		r := NewReader(strings.NewReader(frame), WithBuffer(128))
		_, err := r.ReadFrame()
		large := requireFrameSizeError(t, err, 128, int64(len(frame)))
		if large.Correlated != (length == 128) {
			t.Fatalf("decoded metadata length=%d: correlated=%t", length, large.Correlated)
		}
		if large.Correlated && large.RequestID != strings.Repeat("a", length) {
			t.Fatal("escaped ID was not decoded incrementally")
		}
	}
}

type framePayloadReader struct{}

func (framePayloadReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func TestFrameReaderDrainStorageBound(t *testing.T) {
	const payloadBytes = 32 << 20
	prefix, suffix := `{"type":"response","result":"`, `","request_id":"trailing"}`
	input := io.MultiReader(strings.NewReader(prefix), io.LimitReader(framePayloadReader{}, payloadBytes), strings.NewReader(suffix+"\n{}\n"))
	r := NewReader(input, WithBuffer(128))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := r.ReadFrame()
	runtime.ReadMemStats(&after)
	size := requireFrameSizeError(t, err, 128, int64(len(prefix)+payloadBytes+len(suffix)))
	if !size.Correlated || size.RequestID != "trailing" {
		t.Fatalf("drain lost trailing routing: %+v", size)
	}
	// Total allocated bytes also bounds retained storage. No input payload is
	// preallocated: accumulating the 32 MiB line would exceed this by far.
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 2<<20 {
		t.Fatalf("drain allocated %d bytes for a %d-byte payload; want bounded storage below 2 MiB", allocated, payloadBytes)
	}
	if r.r.Size() != frameReadBufferBytes {
		t.Fatalf("read buffer grew to %d", r.r.Size())
	}
	if next, err := r.ReadFrame(); err != nil || string(next) != "{}" {
		t.Fatalf("next frame = %q, %v", next, err)
	}
}

func TestFrameInspectorDiscardEscapesAllocations(t *testing.T) {
	inspector := newEnvelopeInspector(128)
	inspector.feed([]byte(`{"result":"`))
	chunk := []byte(`\b\f\n\r\t\"\\\/\u0061`)
	allocations := testing.AllocsPerRun(100, func() { inspector.feed(chunk) })
	if allocations != 0 {
		t.Fatalf("discarding escaped payload allocated %g times per chunk; want zero", allocations)
	}
	inspector.feed([]byte(`","type":"response","request_id":"r"}`))
	if _, id, ok := inspector.finish(); !ok || id != "r" {
		t.Fatal("escaped payload lost routing metadata")
	}
}

func BenchmarkFrameInspectorDiscardEscapes(b *testing.B) {
	inspector := newEnvelopeInspector(128)
	inspector.feed([]byte(`{"result":"`))
	chunk := []byte(strings.Repeat(`\b\f\n\r\t`, 1024))
	b.ReportAllocs()
	b.SetBytes(int64(len(chunk)))
	b.ResetTimer()
	for range b.N {
		inspector.feed(chunk)
	}
}
