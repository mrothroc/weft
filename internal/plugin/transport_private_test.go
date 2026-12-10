package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type privateDiagnosticSink struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *privateDiagnosticSink) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *privateDiagnosticSink) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func assertPrivateDiagnosticOutput(t *testing.T, output string) {
	t.Helper()
	for _, marker := range privateDiagnosticMarkers() {
		if strings.Contains(output, marker) {
			t.Fatal("private authority escaped a diagnostic sink")
		}
	}
}

func TestPrivateDiagnosticsCallback(t *testing.T) {
	var output string
	ctx := WithProgress(context.Background(), func(s string) { output += s })
	ctx = WithPrivateDiagnostics(ctx)
	// No transport latch here: this independently tests the pre-Send helper.
	ProgressFromContext(ctx)(privateDiagnosticCanary)
	assertPrivateDiagnosticOutput(t, output)
	if output == "" {
		t.Fatal("safe positive progress notice was lost")
	}
	// The no-inherited-callback path must still install a suppressing callback.
	if ProgressFromContext(WithPrivateDiagnostics(context.Background())) == nil {
		t.Fatal("private scope left fallback progress enabled")
	}
}

func privateDiagnosticFixture(t *testing.T) (*StdioTransport, *privateDiagnosticSink, *privateDiagnosticSink) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_HOME", home)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	transport := NewStdioTransportNamed(self, "private-fixture", "-test.run=^TestPrivateDiagnosticsChild$", "--", "private-diagnostics-child")
	transport.SetEnv("HOME", home)
	transport.SetEnv("WEFT_HOME", home)
	logs, fallback := &privateDiagnosticSink{}, &privateDiagnosticSink{}
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(logger) })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stderr
	os.Stderr = w
	done := make(chan struct{})
	go func() { _, _ = io.Copy(fallback, r); close(done) }()
	t.Cleanup(func() {
		os.Stderr = previous
		_ = w.Close()
		<-done
		_ = r.Close()
		assertPrivateDiagnosticOutput(t, fallback.String())
		assertPrivateDiagnosticOutput(t, logs.String())
	})
	return transport, logs, fallback
}

func enablePrivateDiagnosticsForTest(t *testing.T, value any) {
	t.Helper()
	capability, ok := value.(interface{ EnablePrivateDiagnostics() })
	if !ok {
		t.Fatal("transport lacks pre-start private diagnostics latch")
	}
	capability.EnablePrivateDiagnostics()
}

func privateDiagnosticRequest(t *testing.T, sender pluginSender, ctx context.Context, method string) (*Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return sender.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: method, RequestID: method})
}

func TestPrivateDiagnosticsStdio(t *testing.T) {
	for _, mode := range []string{"transport-alone", "composed", "send-context"} {
		t.Run(mode, func(t *testing.T) {
			transport, _, _ := privateDiagnosticFixture(t)
			if mode != "send-context" {
				enablePrivateDiagnosticsForTest(t, transport)
			}
			if err := transport.Start(); err != nil {
				t.Fatal(err)
			}
			transport.StartReadLoop()
			t.Cleanup(func() { _ = transport.Close() })
			output := &privateDiagnosticSink{}
			ctx := WithProgress(context.Background(), func(s string) { _, _ = output.Write([]byte(s)) })
			if mode != "transport-alone" {
				ctx = WithPrivateDiagnostics(ctx)
			}
			for _, method := range []string{"refuse", "malformed"} {
				_, err := privateDiagnosticRequest(t, transport, ctx, method)
				var pe *ProtocolError
				if !errors.As(err, &pe) {
					t.Fatal("fixture refusal path not reached")
				}
			}
			// Cancellation occurs after observed progress, without timing sleeps.
			held, cancel := context.WithCancel(context.Background())
			reached := make(chan struct{}, 1)
			held = WithProgress(held, func(s string) {
				_, _ = output.Write([]byte(s))
				select {
				case reached <- struct{}{}:
				default:
				}
			})
			finished := make(chan error, 1)
			go func() { _, err := privateDiagnosticRequest(t, transport, held, "hold"); finished <- err }()
			select {
			case <-reached:
			case <-time.After(5 * time.Second):
				t.Fatal("provider progress not reached")
			}
			cancel()
			if err := <-finished; !errors.Is(err, context.Canceled) {
				t.Fatal("fixture did not reach cancellation")
			}
			// No callback/flag: lifetime latch covers fallback and late/orphan output.
			response, err := privateDiagnosticRequest(t, transport, context.Background(), "flush")
			if err != nil || response == nil {
				t.Fatal("late-frame barrier failed")
			}
			var result struct {
				Emitted int `json:"emitted"`
			}
			if json.Unmarshal(response.Result, &result) != nil || result.Emitted < 15 {
				t.Fatal("fixture did not emit all private progress variants")
			}
			_ = transport.Close()
			assertPrivateDiagnosticOutput(t, output.String()+string(transport.Stderr()))
			transport.mu.Lock()
			snapshot := transport.initDiagnostics.Snapshot()
			transport.mu.Unlock()
			encoded, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			assertPrivateDiagnosticOutput(t, string(encoded))
			if output.String() == "" {
				t.Fatal("safe progress positive control missing")
			}
		})
	}
}

func TestPrivateDiagnosticsPublicInstance(t *testing.T) {
	transport, _, _ := privateDiagnosticFixture(t)
	if err := transport.Start(); err != nil {
		t.Fatal(err)
	}
	transport.StartReadLoop()
	t.Cleanup(func() { _ = transport.Close() })
	var output string
	ctx := WithProgress(context.Background(), func(s string) { output += s })
	if _, err := privateDiagnosticRequest(t, transport, ctx, "public"); err != nil {
		t.Fatal(err)
	}
	if output != "benign public progress" {
		t.Fatal("unrelated public instance lost ordinary progress")
	}
}

func TestPrivateDiagnosticsDeadline(t *testing.T) {
	transport, _, _ := privateDiagnosticFixture(t)
	if err := transport.Start(); err != nil {
		t.Fatal(err)
	}
	transport.StartReadLoop()
	t.Cleanup(func() { _ = transport.Close() })
	// Wait for an ordinary reply before arming the real deadline, so process
	// startup is not part of the deadline or used to force a race.
	if _, err := privateDiagnosticRequest(t, transport, context.Background(), "public"); err != nil {
		t.Fatal(err)
	}
	var notices atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ctx = WithPrivateDiagnostics(WithProgress(ctx, func(s string) {
		assertPrivateDiagnosticOutput(t, s)
		notices.Add(1)
	}))
	_, err := privateDiagnosticRequest(t, transport, ctx, "hold")
	if !errors.Is(err, context.DeadlineExceeded) || notices.Load() == 0 {
		t.Fatal("real deadline did not follow reached private progress")
	}
	if _, err := privateDiagnosticRequest(t, transport, context.Background(), "flush"); err != nil {
		t.Fatal("post-deadline late-frame barrier failed")
	}
	_ = transport.Close()
	assertPrivateDiagnosticOutput(t, string(transport.Stderr()))
}

type privateDiagnosticHTTPProbe struct{ calls atomic.Int32 }

func (p *privateDiagnosticHTTPProbe) RoundTrip(*http.Request) (*http.Response, error) {
	p.calls.Add(1)
	return nil, errors.New("fixture network must not be reached")
}

func TestPrivateDiagnosticsUnsupportedHTTP(t *testing.T) {
	probe := &privateDiagnosticHTTPProbe{}
	transport := NewHTTPTransport("https://unused.invalid")
	transport.client = &http.Client{Transport: probe}
	ctx := WithPrivateDiagnostics(context.Background())
	req := &Request{Component: "fixture", Method: "create"}
	for _, streaming := range []bool{false, true} {
		var err error
		if streaming {
			_, err = transport.SendStream(ctx, req, nil)
		} else {
			_, err = transport.Send(ctx, req)
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.ErrorKind() != "private_diagnostics_transport_unsupported" {
			t.Fatal("unsupported private adapter did not return its typed refusal")
		}
	}
	if probe.calls.Load() != 0 {
		t.Fatal("unsupported adapter sent a private request")
	}
}
