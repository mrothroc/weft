package plugin

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

type deadlineCaptureWriter struct {
	transport *StdioTransport
	frames    []map[string]json.RawMessage
}

func (*deadlineCaptureWriter) Close() error { return nil }

// This capture writes synchronously in memory and cannot block on a pipe.
func (*deadlineCaptureWriter) SetWriteDeadline(time.Time) error { return nil }
func (w *deadlineCaptureWriter) Write(raw []byte) (int, error) {
	var frame map[string]json.RawMessage
	if err := json.Unmarshal(raw, &frame); err != nil {
		return 0, err
	}
	w.frames = append(w.frames, frame)
	var id string
	if err := json.Unmarshal(frame["request_id"], &id); err != nil {
		return 0, err
	}
	w.transport.pending[id] <- &Response{Type: TypeResponse, RequestID: id, Result: json.RawMessage(`{}`)}
	return len(raw), nil
}

func TestStdioRequestDeadlineFromContext(t *testing.T) {
	raw := NewStdioTransport("unused")
	w := &deadlineCaptureWriter{transport: raw}
	raw.stdin = w
	request := &Request{Type: TypeRequest, Component: "example", Method: "invoke", Params: json.RawMessage(`{}`), RequestID: "request"}
	request.Deadline = timefmt.Format(time.Unix(1, 0)) // Reused metadata cannot override the invocation context.
	before, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []time.Duration{time.Hour, 2 * time.Hour, 0} {
		ctx := t.Context()
		want := ""
		if offset != 0 {
			deadline := time.Now().UTC().Add(offset)
			bounded, cancel := context.WithDeadline(ctx, deadline)
			defer cancel()
			ctx, want = bounded, timefmt.Format(deadline)
		}
		if _, err := raw.Send(ctx, request); err != nil {
			t.Fatal(err)
		}
		frame := w.frames[len(w.frames)-1]
		got := ""
		if value, ok := frame["deadline"]; ok {
			if err := json.Unmarshal(value, &got); err != nil {
				t.Fatal(err)
			}
		}
		if got != want {
			t.Errorf("serialized deadline=%q want=%q", got, want)
		}
	}
	after, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("Send mutated caller request")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := raw.Send(cancelled, request); err == nil {
		t.Error("cancelled context sent a request")
	}
	if len(w.frames) != 3 {
		t.Fatalf("already-cancelled request wrote frame: count=%d", len(w.frames))
	}
}

func TestRecoverableRequestDeadlineBackstop(t *testing.T) {
	for _, callerBound := range []bool{false, true} {
		t.Run(map[bool]string{false: "backstop", true: "earlier-caller"}[callerBound], func(t *testing.T) {
			raw := NewStdioTransport("unused")
			w := &deadlineCaptureWriter{transport: raw}
			raw.stdin = w
			rt := NewRecoverableTransport("unused", RecoveryConfig{RequestTimeout: time.Hour})
			rt.transport = raw
			ctx := t.Context()
			want := time.Now().UTC().Add(time.Minute)
			if callerBound {
				bounded, stop := context.WithDeadline(ctx, want)
				defer stop()
				ctx = bounded
			}
			start := time.Now()
			if _, err := rt.Send(ctx, &Request{Type: TypeRequest, Component: "example", Method: "invoke", Params: json.RawMessage(`{}`), RequestID: "request"}); err != nil {
				t.Fatal(err)
			}
			end := time.Now()
			var value string
			if err := json.Unmarshal(w.frames[0]["deadline"], &value); err != nil {
				t.Fatal(err)
			}
			deadline, err := timefmt.Parse(value)
			if err != nil {
				t.Fatal(err)
			}
			if value != timefmt.Format(deadline) {
				t.Fatal("noncanonical wire deadline")
			}
			if callerBound {
				if !deadline.Equal(want) {
					t.Fatalf("caller bound=%s want=%s", deadline, want)
				}
			} else if deadline.Before(start.Add(time.Hour)) || deadline.After(end.Add(time.Hour)) {
				t.Fatalf("backstop bound=%s outside invocation window", deadline)
			}
		})
	}
}
