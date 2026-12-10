package cli

import (
	"context"
	"encoding"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"

	"wefthq.dev/weft/internal/redaction"
)

// newStructuredCaptureHandler sanitizes raw values before TextHandler escapes
// them. ReplaceAttr receives resolved LogValuers, including nested groups and
// WithAttrs, and also sees the record message. Its immutable matcher uses the
// same shared environment inventory as the capture writer's backstop.
func newStructuredCaptureHandler(w io.Writer, env []string) (slog.Handler, error) {
	if _, err := redaction.Environment(env); err != nil {
		return nil, err
	}
	return newStructuredCaptureHandlerInventory(w, redaction.Issued.Matcher), nil
}

type captureBinding struct {
	group string
	attrs []slog.Attr
}
type captureHandlerState struct {
	sync.Mutex
	policy redaction.PatternPolicy
}
type captureHandler struct {
	writer    io.Writer
	inventory func() *redaction.Matcher
	bindings  []captureBinding
	state     *captureHandlerState
}

func newStructuredCaptureHandlerInventory(w io.Writer, inventory func() *redaction.Matcher) slog.Handler {
	return &captureHandler{writer: w, inventory: inventory, state: &captureHandlerState{}}
}
func (h *captureHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}
func (h *captureHandler) Handle(ctx context.Context, record slog.Record) error {
	h.state.Lock()
	defer h.state.Unlock()
	stream := redaction.NewStreamWithOptions(h.inventory(), redaction.StreamOptions{Patterns: true})
	stream.UsePatternPolicy(&h.state.policy)
	sanitize := func(raw string) string {
		return strings.Join(append(stream.Push(raw), stream.FinishField()...), "")
	}
	// Keep the 5935 ReplaceAttr boundary before TextHandler escaping. Bindings
	// remain raw in private memory until this Handle's current admitted epoch.
	var next slog.Handler = slog.NewTextHandler(h.writer, &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		a.Key = sanitize(a.Key)
		a.Value = sanitizeCaptureValue(a.Value, sanitize)
		return a
	}})
	for _, binding := range h.bindings {
		if binding.attrs != nil {
			next = next.WithAttrs(binding.attrs)
		} else {
			next = next.WithGroup(sanitize(binding.group))
		}
	}
	return next.Handle(ctx, record)
}
func (h *captureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	copy := *h
	copy.bindings = append(append([]captureBinding(nil), h.bindings...), captureBinding{attrs: append([]slog.Attr{}, attrs...)})
	return &copy
}
func (h *captureHandler) WithGroup(name string) slog.Handler {
	copy := *h
	copy.bindings = append(append([]captureBinding(nil), h.bindings...), captureBinding{group: name})
	return &copy
}

func sanitizeCaptureValue(v slog.Value, sanitize func(string) string) (result slog.Value) {
	// Match TextHandler's panic/nil handling, but sanitize the diagnostic too.
	defer func() {
		if p := recover(); p != nil {
			if rv := reflect.ValueOf(v.Any()); rv.Kind() == reflect.Pointer && rv.IsNil() {
				result = slog.StringValue("<nil>")
			} else {
				result = slog.StringValue(sanitize(fmt.Sprintf("!PANIC: %v", p)))
			}
		}
	}()
	switch v.Kind() {
	case slog.KindString:
		return slog.StringValue(sanitize(v.String()))
	case slog.KindAny:
		// Materialize exactly what TextHandler would print, before quoting.
		// This also prevents a Stringer/error from being evaluated again later.
		if tm, ok := v.Any().(encoding.TextMarshaler); ok {
			data, err := tm.MarshalText()
			if err != nil {
				return slog.StringValue(sanitize("!ERROR:" + err.Error()))
			}
			return slog.StringValue(sanitize(string(data)))
		}
		rv := reflect.ValueOf(v.Any())
		if rv.IsValid() && rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
			// TextHandler always quotes byte slices, even when no quoting is
			// needed. Keep that representation for named byte slices too.
			return slog.AnyValue([]byte(sanitize(string(rv.Bytes()))))
		}
		return slog.StringValue(sanitize(fmt.Sprintf("%+v", v.Any())))
	default:
		raw := fmt.Sprint(v.Any())
		safe := sanitize(raw)
		if safe != raw {
			return slog.StringValue(safe)
		}
		return v
	}
}
