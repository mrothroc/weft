package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

const numericSecret = "12345678"

type diagnosticNumber int64

func numericDiagnosticDetails() map[string]any {
	return map[string]any{"number": float64(12345678), "raw": json.RawMessage(`{"nested":12345678}`), "literal": json.Number(numericSecret), "typed": struct{ Value int64 }{12345678}, "public": float64(42)}
}

func TestNumericSecretTransportBoundary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_TASK_TOKEN", numericSecret)
	for _, backend := range []string{"stdio", "embedded"} {
		t.Run(backend, func(t *testing.T) {
			var send func(*Request) (*Response, error)
			if backend == "stdio" {
				self, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				tr := NewStdioTransportNamed(self, "numeric-boundary", "-test.run=^TestTransportSecretBoundaryChild$", "--", "boundary-child")
				tr.SetEnv("WEFT_TASK_TOKEN", numericSecret)
				if err := tr.Start(); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tr.Close() }()
				if _, err := Handshake(tr, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
					t.Fatal(err)
				}
				tr.StartReadLoop()
				send = func(req *Request) (*Response, error) { return tr.Send(t.Context(), req) }
			} else {
				tr := NewEmbeddedTransport()
				for _, method := range []string{"numeric-error", "numeric-success"} {
					if err := tr.RegisterHandler("tools", method, func(context.Context, json.RawMessage) (json.RawMessage, error) {
						reply := boundaryReply(method)
						if reply.Error != nil {
							return nil, reply.Error
						}
						return reply.Result, nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				send = func(req *Request) (*Response, error) { return tr.Send(t.Context(), req) }
			}
			response, err := send(&Request{Component: "tools", Method: "numeric-error"})
			if err == nil && response != nil {
				err = response.Error
			}
			var pe *ProtocolError
			if !errors.As(err, &pe) {
				t.Fatal("missing diagnostic")
			}
			raw, err := json.Marshal(pe)
			if err != nil || bytes.Contains(raw, []byte(numericSecret)) {
				t.Fatal("numeric secret escaped error details")
			}
			if pe.Details["public"] != float64(42) {
				t.Fatal("public number changed type or value")
			}
			response, err = send(&Request{Component: "tools", Method: "numeric-success"})
			if err != nil || response == nil || string(response.Result) != `{"requested":12345678}` {
				t.Fatal("successful numeric data changed")
			}
		})
	}
}

func TestNumericSecretScalarsAndLogs(t *testing.T) {
	redactor := newSecretValueRedactor([]string{"WEFT_TASK_TOKEN=" + numericSecret})
	for _, value := range []any{int(12345678), int64(12345678), uint(12345678), uint64(12345678), float32(12345678), float64(12345678), json.Number(numericSecret), diagnosticNumber(12345678)} {
		safe, ok := sanitizeDiagnosticValue(redactor, value)
		if !ok || safe != "[REDACTED]" {
			t.Errorf("numeric scalar was not redacted: %T", value)
		}
	}
	for _, value := range []any{nil, true, false, int8(42), int16(42), int32(42), int64(42), uint8(42), uint16(42), uint32(42), uint64(42), uintptr(42), float32(42), float64(42), json.Number("42"), diagnosticNumber(42)} {
		safe, ok := sanitizeDiagnosticValue(redactor, value)
		if !ok || !reflect.DeepEqual(safe, value) {
			t.Errorf("public scalar changed type or value: %T", value)
		}
	}
	// Error strings already pass through the shared matcher after fmt rendering.
	_, err := sanitizePluginIngress(redactor, nil, fmt.Errorf("detail %v", struct{ Value int64 }{12345678}))
	if err == nil || strings.Contains(err.Error(), numericSecret) {
		t.Fatal("formatted struct error escaped")
	}
	for _, jsonFormat := range []bool{false, true} {
		t.Run(fmt.Sprint(jsonFormat), func(t *testing.T) {
			var output bytes.Buffer
			var base slog.Handler = slog.NewTextHandler(&output, nil)
			if jsonFormat {
				base = slog.NewJSONHandler(&output, nil)
			}
			logger := slog.New(NewSecretLogHandler(base, []string{"WEFT_TASK_TOKEN=" + numericSecret}))
			attrs := []slog.Attr{slog.Int("integer", 12345678), slog.Uint64("unsigned", 12345678), slog.Float64("float", 12345678), slog.Duration("duration", time.Duration(12345678)), slog.Time("time", time.Date(2024, 1, 1, 0, 0, 0, 123456780, time.UTC)), slog.Any("alias", diagnosticNumber(12345678)), slog.Any("raw", json.RawMessage(`{"number":12345678}`)), slog.Any("typed", struct{ Value int64 }{12345678}), slog.Int("public", 42)}
			logger.LogAttrs(t.Context(), slog.LevelInfo, "diagnostic", attrs...)
			logger.With("bound", int64(12345678)).Info("bound diagnostic")
			if strings.Contains(output.String(), numericSecret) {
				t.Fatal("numeric secret escaped log rendering")
			}
			control := "public=42"
			if jsonFormat {
				control = `"public":42`
			}
			if !strings.Contains(output.String(), control) {
				t.Fatal("public log scalar changed")
			}
		})
	}
}

func TestNumericSecretAlternativeFloatRendering(t *testing.T) {
	// Text and JSON choose different decimal/exponent spellings for this value.
	const secret = "1.2345678"
	for _, jsonFormat := range []bool{false, true} {
		var output bytes.Buffer
		var base slog.Handler = slog.NewTextHandler(&output, nil)
		if jsonFormat {
			base = slog.NewJSONHandler(&output, nil)
		}
		logger := slog.New(NewSecretLogHandler(base, []string{"WEFT_TASK_TOKEN=" + secret}))
		logger.Info("diagnostic", "float", float64(12345678))
		if strings.Contains(output.String(), secret) || !strings.Contains(output.String(), "[REDACTED]") {
			t.Error("text float rendering did not receive the shared scalar policy")
		}
	}
}

func TestNumericSecretNonfiniteLogControl(t *testing.T) {
	base := &testLogHandler{}
	logger := slog.New(NewSecretLogHandler(base, []string{"WEFT_TASK_TOKEN=" + numericSecret}))
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		logger.Info("diagnostic", "public", value)
		record := base.records[len(base.records)-1]
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Value.Kind() != slog.KindFloat64 {
				t.Error("unmatched nonfinite log scalar changed type")
				return false
			}
			actual := attr.Value.Float64()
			if actual != value && !(math.IsNaN(value) && math.IsNaN(actual)) {
				t.Error("unmatched nonfinite log scalar changed value")
			}
			return true
		})
	}
}
