package cli

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
)

// Exercise the production handler, writer and sink, not a preformatted Write.
func TestStructuredCaptureRedactsLFSecretBeforePersistence(t *testing.T) {
	const left, right = "vwxmnopq", "rstuvwxy"
	const secret = left + "\n" + right
	t.Setenv("WEFT_API_TOKEN", secret)
	env := os.Environ()
	admitted := false
	for _, value := range redaction.EnvValues(env) {
		admitted = admitted || value == secret
	}
	if !admitted || len(secret) < redaction.MinEnvValueLen {
		t.Fatal("fixture was not admitted by production environment inventory")
	}
	if got := logsink.DefaultRedactor(env).Redact(secret); strings.Contains(got, left) || strings.Contains(got, right) {
		t.Fatal("literal control was not redacted before slog formatting")
	}
	for _, mode := range []string{"message", "error_attribute", "stringer", "logvaluer", "nested_group", "bound_group", "bytes", "text_marshaler", "standard_log"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worker.log")
			sink, err := logsink.Open(path, logsink.Options{Redactor: logsink.DefaultRedactor(env)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sink.Close() })
			writer := &structuredCaptureWriter{redactor: logsink.DefaultRedactor(env), writer: sink}
			// The formatter fixture owns its explicit inventory; unrelated issued
			// test credentials must not erase its control.
			handler := newStructuredCaptureHandlerInventory(writer, func() *redaction.Matcher { return redaction.New(redaction.EnvValues(env)...) })
			logger := slog.New(handler)
			switch mode {
			case "message":
				logger.Info("LIVE_CONTROL " + secret)
			case "error_attribute":
				logger.Warn("LIVE_CONTROL", "error", fmt.Errorf("operation failed: %s", secret))
			case "stringer":
				logger.Info("LIVE_CONTROL", "value", captureStringer(secret))
			case "logvaluer":
				logger.Info("LIVE_CONTROL", "value", captureLogValuer(secret))
			case "nested_group":
				logger.Info("LIVE_CONTROL", slog.Group("outer", slog.Group("inner", slog.Any("value", captureLogValuer(secret)))))
			case "bound_group":
				logger.WithGroup("outer").With(slog.Group("inner", slog.Any("value", captureLogValuer(secret)))).Info("LIVE_CONTROL")
			case "bytes":
				logger.Info("LIVE_CONTROL", "value", []byte(secret))
			case "text_marshaler":
				logger.Info("LIVE_CONTROL", "value", captureTextMarshaler(secret))
			case "standard_log":
				oldLogger, oldWriter, oldFlags := slog.Default(), log.Writer(), log.Flags()
				oldLevel := slog.SetLogLoggerLevel(slog.LevelInfo)
				defer func() {
					slog.SetDefault(oldLogger)
					log.SetOutput(oldWriter)
					log.SetFlags(oldFlags)
					slog.SetLogLoggerLevel(oldLevel)
				}()
				slog.SetDefault(logger)
				log.Print("LIVE_CONTROL " + secret)
			}
			if err := sink.Close(); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "LIVE_CONTROL") {
				t.Fatal("record did not reach disk")
			}
			for _, fragment := range []string{left, right} {
				if strings.Contains(string(data), fragment) {
					t.Errorf("secret fragment %q persisted through TextHandler and both production redactors: %q", fragment, data)
				}
			}
		})
	}
}

type captureStringer string

func (s captureStringer) String() string { return string(s) }

type captureLogValuer string

func (s captureLogValuer) LogValue() slog.Value {
	return slog.AnyValue(captureStringer(s))
}

type captureTextMarshaler string

func (s captureTextMarshaler) MarshalText() ([]byte, error) { return []byte(s), nil }

func TestStructuredCaptureOrdinaryOutput(t *testing.T) {
	const golden = "level=INFO msg=\"ordinary line\\nnext\" app=worker outer.bound=\"with spaces\" outer.inner.count=3 outer.inner.ok=true outer.inner.ratio=1.5 outer.inner.wait=2s outer.inner.at=2026-01-02T03:04:05.000Z outer.inner.error=\"operation failed\" outer.inner.stringer=\"string value\" outer.inner.resolved=resolved outer.inner.text=\"text value\" outer.inner.bytes=\"plain\" outer.inner.named_bytes=\"named\" outer.inner.object={Name:sample} outer.inner.nil=<nil>\n"
	type namedBytes []byte
	var baseline, captured bytes.Buffer
	for _, h := range []slog.Handler{
		slog.NewTextHandler(&baseline, &slog.HandlerOptions{Level: slog.LevelInfo}),
		newStructuredCaptureHandlerInventory(&structuredCaptureWriter{writer: &captured, redactor: logsink.NewRedactor(nil)}, func() *redaction.Matcher { return redaction.New() }),
	} {
		h = h.WithAttrs([]slog.Attr{slog.String("app", "worker")}).WithGroup("outer").WithAttrs([]slog.Attr{slog.String("bound", "with spaces")}).WithGroup("inner")
		r := slog.NewRecord(time.Time{}, slog.LevelInfo, "ordinary line\nnext", 0)
		r.AddAttrs(slog.Int("count", 3), slog.Bool("ok", true), slog.Float64("ratio", 1.5), slog.Duration("wait", 2*time.Second),
			slog.Time("at", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)),
			slog.Any("error", fmt.Errorf("operation failed")), slog.Any("stringer", captureStringer("string value")),
			slog.Any("resolved", captureLogValuer("resolved")), slog.Any("text", captureTextMarshaler("text value")),
			slog.Any("bytes", []byte("plain")), slog.Any("named_bytes", namedBytes("named")),
			slog.Any("object", struct{ Name string }{"sample"}), slog.Any("nil", nil))
		if err := h.Handle(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	for name, got := range map[string]string{"baseline": baseline.String(), "captured": captured.String()} {
		if got != golden {
			t.Errorf("%s output:\n got %q\nwant %q", name, got, golden)
		}
	}
}

func TestWorkerStructuredSplitCalls(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(newStructuredCaptureHandlerInventory(&output, func() *redaction.Matcher { return redaction.New("ABCDEFGH") }))
	logger.Info("plain CD")
	logger.Info("plain FGH")
	if !strings.Contains(output.String(), "plain CD") || !strings.Contains(output.String(), "plain FGH") {
		t.Fatal("owned fields lost ordinary short substrings")
	}
	if !strings.Contains(output.String(), "plain") {
		t.Fatal("ordinary disjoint controls missing")
	}
}
func TestWorkerStructuredPEMAcrossCalls(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(newStructuredCaptureHandlerInventory(&output, func() *redaction.Matcher { return redaction.New("ABCDEFGH") }))
	logger.Info("-----BEGIN PRIVATE KEY-----")
	logger.Info("secretkeymaterial")
	logger.Info("-----END PRIVATE KEY-----")
	logger.Info("ordinary")
	if strings.Contains(output.String(), "secretkeymaterial") || !strings.Contains(output.String(), "ordinary") {
		t.Fatal("structured original PEM context lost across calls")
	}
}

func TestWorkerStructuredCurrentInventoryForBoundAttrs(t *testing.T) {
	const secret = "late-worker-credential\nfor-bound-attributes"
	var output bytes.Buffer
	handler, err := newStructuredCaptureHandler(&output, nil)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(handler).With("credential", secret)
	if err := redaction.Issued.Admit(secret); err != nil {
		t.Fatal(err)
	}
	logger.Info("~~~")
	if strings.Contains(output.String(), "late-worker-credential") || strings.Contains(output.String(), "for-bound-attributes") {
		t.Fatal("bound attributes cached before current admission epoch")
	}
}

func TestWorkerStructuredDelegatedCredentialRedaction(t *testing.T) {
	const token = "fixture-gate-worker-log-secret"
	var output bytes.Buffer
	// Own the inventory so other tests' credentials cannot mask the control.
	var inventory redaction.Inventory
	handler := newStructuredCaptureHandlerInventory(&output, inventory.Matcher)
	if err := inventory.Admit(token); err != nil {
		t.Fatal(err)
	}
	slog.New(handler).Warn("gate diagnostic "+token, "detail", token, "control", "QZX24680")
	text := output.String()
	if strings.Contains(text, token) {
		t.Fatal("worker structured log leaked the delegated credential")
	}
	if !strings.Contains(text, redaction.Marker) {
		t.Fatal("worker structured log did not record a redaction")
	}
	if !strings.Contains(text, "QZX24680") {
		t.Fatal("worker structured log lost the non-secret control field")
	}
}
