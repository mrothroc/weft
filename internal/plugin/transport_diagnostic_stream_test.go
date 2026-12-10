package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/redaction"

	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/logtail"
)

const streamSecret = "distinctLEFT-halfRIGHT-distinct"

func TestDiagnosticStreamChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "diagnostic-stream-child" {
		return
	}
	r, w := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	for {
		raw, err := r.ReadFrame()
		if err != nil {
			return
		}
		var req Request
		if json.Unmarshal(raw, &req) != nil {
			os.Exit(2)
		}
		if req.Type == TypeShutdown {
			return
		}
		id := req.RequestID
		if req.Method == "fallback" {
			id = "unknown"
		}
		messages := []string{"ordinary before", streamSecret[:13], streamSecret[13:], "ordinary after"}
		if req.Method == "pem-policy" {
			messages = []string{"ordinary before\n", "-----BEGIN PRIVATE KEY-----\n", "secretkeymaterial\n", "-----END PRIVATE KEY-----\n", "ordinary after\n"}
		}
		if req.Method == "prefix" || req.Method == "cancel" {
			messages = []string{"ordinary d"}
		}
		for _, msg := range messages {
			if err := w.WriteFrame(wire.Progress{Type: TypeProgress, RequestID: id, Message: msg}); err != nil {
				os.Exit(2)
			}
			if _, err := fmt.Fprintln(os.Stderr, msg); err != nil {
				os.Exit(2)
			}
		}
		if req.Method == "cancel" {
			if err := w.WriteFrame(wire.Progress{Type: TypeProgress, RequestID: "barrier", Message: "ready"}); err != nil {
				os.Exit(2)
			}
			continue
		}
		if err := w.WriteFrame(Response{Type: TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(`{}`)}); err != nil {
			os.Exit(2)
		}
	}
}

func TestDiagnosticStreamPersisted(t *testing.T) {
	for _, mode := range []string{"callback", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("WEFT_API_TOKEN", streamSecret)
			path := filepath.Join(t.TempDir(), "worker.log")
			sink, err := logsink.Open(path, logsink.Options{CaptureInventory: &redaction.Inventory{}, Redactor: logsink.DefaultRedactor(os.Environ())})
			if err != nil {
				t.Fatal(err)
			}
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(old)
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			prev := os.Stderr
			os.Stderr = w
			done := make(chan struct{})
			go func() { _, _ = io.Copy(sink, r); close(done) }()
			defer func() { os.Stderr = prev; _ = w.Close(); <-done; _ = r.Close(); _ = sink.Close() }()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			tr := NewStdioTransportNamed(self, "stream-fixture", "-test.run=^TestDiagnosticStreamChild$", "--", "diagnostic-stream-child")
			if err := tr.Start(); err != nil {
				t.Fatal(err)
			}
			tr.StartReadLoop()
			defer func() { _ = tr.Close() }()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if mode == "callback" {
				ctx = WithProgress(ctx, func(msg string) { _, _ = fmt.Fprintln(sink, "callback: "+msg) })
			}
			if _, err := tr.Send(ctx, &Request{Type: TypeRequest, RequestID: "stream-request", Method: mode}); err != nil {
				t.Fatal(err)
			}
			if err := tr.Close(); err != nil {
				t.Fatal(err)
			}
			os.Stderr = prev
			_ = w.Close()
			<-done
			_ = r.Close()
			_ = sink.Close()
			// Deferred cleanup also handles early failures.
			t.Setenv("WEFT_API_TOKEN", "")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tailer, err := logtail.NewAt(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			tail, err := tailer.Tail("worker", 100)
			if err != nil {
				t.Fatal(err)
			}
			for _, output := range []string{string(data), string(tail), string(tr.Stderr())} {
				for _, part := range []string{streamSecret[:13], streamSecret[13:]} {
					if strings.Contains(output, part) {
						t.Errorf("secret fragment persisted: %q", output)
					}
				}
				if !strings.Contains(output, "ordinary before") || !strings.Contains(output, "ordinary after") {
					t.Errorf("ordinary diagnostics lost: %q", output)
				}
			}
		})
	}
}

func TestDiagnosticStreamLifecycle(t *testing.T) {
	for _, finish := range []string{"request-end", "callback-removal", "transport-end", "abort", "close", "private-latch"} {
		t.Run(finish, func(t *testing.T) {
			var got []string
			tr := NewStdioTransportNamed("unused", "lifecycle")
			tr.stderrRedactor = newSecretValueRedactor([]string{"WEFT_API_TOKEN=" + streamSecret})
			tr.stderrRedactorSet = true
			tr.progressCallbacks["r"] = func(s string) { got = append(got, s) }
			tr.deliverProgress(stdioFrame{RequestID: "r", Message: "ordinary d"})
			if len(got) != 0 {
				t.Fatalf("prefix record escaped before finish: %q", got)
			}
			switch finish {
			case "private-latch":
				tr.EnablePrivateDiagnostics()
				tr.finishDiagnostics(true, true)
			case "request-end", "callback-removal":
				tr.mu.Lock()
				tr.finishProgressLocked("r")
				delete(tr.progressCallbacks, "r")
				tr.mu.Unlock()
				tr.drainDiagnostics()
			case "abort":
				tr.abortStdio("test abort")
			case "close":
				if err := tr.Close(); err != nil {
					t.Fatal(err)
				}
			default:
				tr.finishDiagnostics(true, true)
			}
			if finish == "private-latch" {
				if len(got) != 0 {
					t.Fatal("private latch flushed held output")
				}
				return
			}
			if len(got) != 1 || got[0] != "ordinary [REDACTED]" {
				t.Fatalf("finish must mask ordinary suffix prefix: %q", got)
			}
			tr.finishDiagnostics(true, true)
			if len(got) != 1 {
				t.Fatal("duplicate finalization")
			}
		})
	}
}

func TestDiagnosticStreamIsolationAndOrdinary(t *testing.T) {
	tr := NewStdioTransportNamed("unused", "isolation")
	tr.stderrRedactor = newSecretValueRedactor([]string{"WEFT_API_TOKEN=" + streamSecret})
	var a, b []string
	tr.progressCallbacks["a"] = func(s string) { a = append(a, s) }
	tr.progressCallbacks["b"] = func(s string) { b = append(b, s) }
	tr.deliverProgress(stdioFrame{RequestID: "a", Message: streamSecret[:13]})
	tr.deliverProgress(stdioFrame{RequestID: "b", Message: "ordinary 100% \"quoted\""})
	if len(a) != 0 || len(b) != 1 || b[0] != "ordinary 100% \"quoted\"" {
		t.Fatal("request streams mixed or ordinary payload changed")
	}
	tr.deliverProgress(stdioFrame{RequestID: "a", Message: streamSecret[13:]})
	tr.finishDiagnostics(true, true)
	if strings.Contains(strings.Join(a, ""), streamSecret[:13]) || strings.Contains(strings.Join(a, ""), streamSecret[13:]) {
		t.Fatal("split request leaked")
	}
	// A mismatching next record releases the held ordinary prefix without joining records.
	a = nil
	tr.deliverProgress(stdioFrame{RequestID: "a", Message: "ordinary d"})
	tr.deliverProgress(stdioFrame{RequestID: "a", Message: "X continues"})
	if len(a) != 2 || a[0] != "ordinary d" || a[1] != "X continues" {
		t.Fatalf("ordinary boundaries changed: %q", a)
	}
}

func TestDiagnosticStreamFirstFragmentNeverPersisted(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", streamSecret)
	path := filepath.Join(t.TempDir(), "first.log")
	sink, err := logsink.Open(path, logsink.Options{CaptureInventory: &redaction.Inventory{}, Redactor: logsink.DefaultRedactor(os.Environ())})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sink.Close() }()
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	tr := NewStdioTransportNamed("unused", "first-fragment")
	tr.stderrRedactor = newSecretValueRedactor(os.Environ())
	tr.progressCallbacks["r"] = func(s string) { _, _ = fmt.Fprintln(sink, s) }
	tr.deliverProgress(stdioFrame{RequestID: "r", Message: streamSecret[:13]})
	tr.observeStderr(streamSecret[:13], tr.stderrRedactor)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), streamSecret[:13]) || len(tr.Stderr()) != 0 {
		t.Fatal("first fragment reached file or stderr ring before continuation")
	}
	tr.deliverProgress(stdioFrame{RequestID: "r", Message: streamSecret[13:]})
	tr.observeStderr(streamSecret[13:], tr.stderrRedactor)
	tr.finishDiagnostics(true, true)
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{streamSecret[:13], streamSecret[13:]} {
		if strings.Contains(string(data), part) {
			t.Fatal("continuation fragment persisted")
		}
	}
}

func TestDiagnosticStreamAdjacentPolicies(t *testing.T) {
	// One ingress matcher must cover both overlapping secrets and JSON token fields.
	tr := NewStdioTransportNamed("unused", "adjacent")
	tr.stderrRedactor = newSecretValueRedactor([]string{"WEFT_API_TOKEN=abcdefghij", "WEFT_REFRESH_TOKEN=fghijklmno", `WEFT_WORKER_CREDENTIAL={"access_token":"access-canary","refresh_token":"refresh-canary"}`})
	for _, raw := range []string{"abcdefghijklmno", "access-canary", "refresh-canary"} {
		if got := tr.redactDiagnosticString(raw); got != secretRedactionMarker {
			t.Fatalf("adjacent ingress policy failed: %q", got)
		}
	}
}

func TestDiagnosticStreamFallbackLifecycle(t *testing.T) {
	tr := NewStdioTransportNamed("unused", "fallback")
	tr.stderrRedactor = newSecretValueRedactor([]string{"WEFT_API_TOKEN=" + streamSecret})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = previous; _ = w.Close(); _ = r.Close() }()
	tr.deliverProgress(stdioFrame{RequestID: "unknown", Message: "ordinary before"})
	tr.deliverProgress(stdioFrame{RequestID: "late", Message: streamSecret[:13]})
	tr.deliverProgress(stdioFrame{RequestID: "", Message: streamSecret[13:]})
	tr.deliverProgress(stdioFrame{RequestID: "other", Message: "ordinary d"})
	if len(tr.progressStreams) != 0 || tr.fallbackStream == nil {
		t.Fatal("fallback allocated request streams")
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, part := range []string{streamSecret[:13], streamSecret[13:]} {
		if strings.Contains(text, part) {
			t.Error("fallback fragment leaked")
		}
	}
	for _, want := range []string{"ordinary before", "ordinary [REDACTED]", `request="late"`, `request=""`, `request="other"`} {
		if !strings.Contains(text, want) {
			t.Errorf("fallback lost content or identity %q: %q", want, text)
		}
	}
}

func TestDiagnosticStreamRequestFinishReal(t *testing.T) {
	tr, _, _ := privateDiagnosticFixture(t)
	tr.SetEnv("WEFT_API_TOKEN", streamSecret)
	// Use the split fixture with one ordinary message ending in a short prefix.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr.cmd = exec.Command(self, "-test.run=^TestDiagnosticStreamChild$", "--", "diagnostic-stream-child")
	tr.SetEnv("WEFT_API_TOKEN", streamSecret)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	defer func() { _ = tr.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var output privateDiagnosticSink
	ctx = WithProgress(ctx, func(s string) { _, _ = output.Write([]byte(s)) })
	if _, err := tr.Send(ctx, &Request{Type: TypeRequest, RequestID: "prefix", Method: "prefix"}); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); got != "ordinary [REDACTED]" {
		t.Fatalf("request end did not finish held prefix: %q", got)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if got := string(tr.Stderr()); got != "ordinary [REDACTED]\n" {
		t.Fatalf("stderr EOF did not mask held prefix: %q", got)
	}
}

func TestDiagnosticStreamCancellationReal(t *testing.T) {
	tr, _, _ := privateDiagnosticFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr.cmd = exec.Command(self, "-test.run=^TestDiagnosticStreamChild$", "--", "diagnostic-stream-child")
	tr.SetEnv("WEFT_API_TOKEN", streamSecret)
	ready := make(chan struct{})
	tr.progressCallbacks["barrier"] = func(string) { close(ready) }
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	defer func() { _ = tr.Close() }()
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	var output privateDiagnosticSink
	ctx = WithProgress(ctx, func(s string) { _, _ = output.Write([]byte(s)) })
	result := make(chan error, 1)
	go func() {
		_, err := tr.Send(ctx, &Request{Type: TypeRequest, RequestID: "cancelled", Method: "cancel"})
		result <- err
	}()
	select {
	case <-ready:
	case <-deadline.Done():
		t.Fatal("fixture barrier timed out")
	}
	if output.String() != "" {
		t.Fatal("held prefix escaped before cancellation")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-deadline.Done():
		t.Fatal("cancel did not return")
	}
	if got := output.String(); got != "ordinary [REDACTED]" {
		t.Fatalf("cancellation failed to finish held prefix: %q", got)
	}
}

func TestDiagnosticStreamOrdinaryStderr(t *testing.T) {
	tr := NewStdioTransportNamed("unused", "ordinary-fixture")
	tr.stderrRedactor = newSecretValueRedactor([]string{"WEFT_API_TOKEN=" + streamSecret})
	logs := &privateDiagnosticSink{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	for _, line := range []string{"plain 100% diagnostic", "", `quote " and slash \\`} {
		tr.observeStderr(line, tr.stderrRedactor)
	}
	tr.finishDiagnostics(false, true)
	if got := string(tr.Stderr()); got != "plain 100% diagnostic\n\nquote \" and slash \\\\\n" {
		t.Fatalf("ordinary stderr bytes changed: %q", got)
	}
	text := logs.String()
	if strings.Count(text, `msg="plugin stderr"`) != 3 || strings.Count(text, "plugin=ordinary-fixture source=stderr") != 3 {
		t.Fatalf("stderr records or identity changed: %s", text)
	}
}

func TestDiagnosticCaptureCapacityNeverFallsBackToSharedFD(t *testing.T) {
	dr, dw := io.Pipe()
	ar, aw := io.Pipe()
	client := logsink.NewCaptureClient(dw, ar)
	defer func() { _ = client.Disconnect(); _ = dr.Close(); _ = aw.Close() }()
	restore := logsink.InstallCapture(client)
	defer restore()
	raw, e := os.CreateTemp(t.TempDir(), "raw-stderr")
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = raw.Close() }()
	previous := os.Stderr
	os.Stderr = raw
	defer func() { os.Stderr = previous }()
	failed := make(chan bool, 1)
	go func() {
		r := wire.NewReader(dr)
		b, e := r.ReadFrame()
		if e != nil {
			return
		}
		var f logsink.CaptureFrame
		if json.Unmarshal(b, &f) != nil {
			return
		}
		_ = logsink.NewCaptureFrameWriter(aw).WriteFrame(logsink.CaptureAck{Sequence: f.Sequence, Status: "REFUSED_CAPACITY"})
		b, e = r.ReadFrame()
		if e == nil && json.Unmarshal(b, &f) == nil {
			failed <- f.Op == "FAIL"
		}
	}()
	transport := &StdioTransport{}
	transport.decorateDiagnostic(sanitizedDiagnostic{text: "ordinary refused diagnostic", source: "progress"}, "fixture", "request")
	stat, e := raw.Stat()
	if e != nil {
		t.Fatal(e)
	}
	if stat.Size() != 0 {
		t.Fatal("refused owned diagnostics merged into shared raw descriptor")
	}
	select {
	case ok := <-failed:
		if !ok {
			t.Fatal("owned capture refusal did not report failure")
		}
	case <-time.After(time.Second):
		t.Fatal("owned capture refusal silently dropped diagnostics")
	}
	if !client.ManagedFailure() {
		t.Fatal("owned capture refusal did not cancel capture")
	}
}

func TestDiagnosticStreamOriginalPEMBeforeLiteralDecoration(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "BEGIN PRIVATE KEY")
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	tr := NewStdioTransportNamed(self, "pem-policy-fixture", "-test.run=^TestDiagnosticStreamChild$", "--", "diagnostic-stream-child")
	if e = tr.Start(); e != nil {
		t.Fatal(e)
	}
	tr.StartReadLoop()
	defer func() { _ = tr.Close() }()
	var out strings.Builder
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = WithProgress(ctx, func(s string) { out.WriteString(s) })
	if _, e = tr.Send(ctx, &Request{Type: TypeRequest, RequestID: "pem-policy", Method: "pem-policy"}); e != nil {
		t.Fatal(e)
	}
	if e = tr.Close(); e != nil {
		t.Fatal(e)
	}
	for _, view := range []string{out.String(), string(tr.Stderr())} {
		if strings.Contains(view, "secretkeymaterial") {
			t.Fatal("upstream literal replacement destroyed original PEM context: " + view)
		}
		if !strings.Contains(view, "ordinary before") || !strings.Contains(view, "ordinary after") || !strings.Contains(view, "[REDACTED]") {
			t.Fatal("PEM context lost ordinary diagnostic controls: " + view)
		}
	}
}

func TestPluginErrorOriginalPEMBeforeLiteralReplacement(t *testing.T) {
	matcher := newSecretValueRedactor([]string{"WEFT_API_TOKEN=BEGIN PRIVATE KEY"})
	text := "ordinary before\n-----BEGIN PRIVATE KEY-----\nsecretkeymaterial\n-----END PRIVATE KEY-----\nordinary after"
	_, err := sanitizePluginIngress(matcher, nil, errors.New(text))
	if err == nil {
		t.Fatal("error classification lost")
	}
	if strings.Contains(err.Error(), "secretkeymaterial") {
		t.Fatal("error literal replacement destroyed original PEM context: " + err.Error())
	}
	if !strings.Contains(err.Error(), "ordinary before") || !strings.Contains(err.Error(), "ordinary after") {
		t.Fatal("PEM error masking lost ordinary context")
	}
}
