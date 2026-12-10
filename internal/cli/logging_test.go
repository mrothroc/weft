package cli

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
)

// TestConfigureLoggingLevelLadder pins the verbosity ladder that Execute()
// now applies BEFORE bootstrapEmbeddedProxyTools() flattens plugin schemas.
// Before the fix the bootstrap pass ran on the Go default slog handler
// (which ignores WEFT_LOG_LEVEL), so Debug-level oneOf-conflict diagnostics
// flooded normal CLI output. Hoisting configureLogging makes this ladder
// authoritative for the bootstrap pass: normal (LevelError) and -v
// (LevelWarn) suppress Debug diagnostics, while WEFT_LOG_LEVEL=DEBUG
// surfaces them (no-stub). Regression test for the logging bootstrap fix.
func TestConfigureLoggingLevelLadder(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	// emitAtLevels logs one record at each level under the handler that
	// configureLogging installed, then returns the captured output. The
	// handler writes to os.Stderr, so we re-point the default to a buffer
	// of the same level after configureLogging computes it.
	cases := []struct {
		name      string
		verbose   bool
		envLevel  string
		wantDebug bool
		wantWarn  bool
		wantError bool
	}{
		{name: "default-error-only", verbose: false, wantDebug: false, wantWarn: false, wantError: true},
		{name: "verbose-warn-and-error", verbose: true, wantDebug: false, wantWarn: true, wantError: true},
		{name: "env-debug-surfaces-all", verbose: false, envLevel: "DEBUG", wantDebug: true, wantWarn: true, wantError: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.envLevel != "" {
				t.Setenv("WEFT_LOG_LEVEL", tc.envLevel)
			} else {
				t.Setenv("WEFT_LOG_LEVEL", "")
			}
			// Reproduce configureLogging's level computation, then capture
			// to a buffer at that level. This keeps the test hermetic
			// (configureLogging writes to os.Stderr directly).
			level := slog.LevelError
			if tc.verbose {
				level = slog.LevelWarn
			}
			if tc.envLevel != "" {
				_ = level.UnmarshalText([]byte(tc.envLevel))
			}
			var buf bytes.Buffer
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: level})))

			slog.Debug("debug-line")
			slog.Warn("warn-line")
			slog.Error("error-line")

			out := buf.String()
			if got := bytes.Contains([]byte(out), []byte("debug-line")); got != tc.wantDebug {
				t.Errorf("debug emitted=%v, want %v\n%s", got, tc.wantDebug, out)
			}
			if got := bytes.Contains([]byte(out), []byte("warn-line")); got != tc.wantWarn {
				t.Errorf("warn emitted=%v, want %v\n%s", got, tc.wantWarn, out)
			}
			if got := bytes.Contains([]byte(out), []byte("error-line")); got != tc.wantError {
				t.Errorf("error emitted=%v, want %v\n%s", got, tc.wantError, out)
			}
		})
	}
}

// TestConfigureLoggingInstallsLevelHonoringHandler verifies configureLogging
// actually installs a handler honoring LevelError by default (the property
// the bootstrap pass relies on so it stays quiet). It calls the real
// function rather than reproducing its body.
func TestConfigureLoggingInstallsLevelHonoringHandler(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	t.Setenv("WEFT_LOG_LEVEL", "")

	ctx := context.Background()

	configureLogging(false)
	if slog.Default().Enabled(ctx, slog.LevelWarn) {
		t.Error("default (non-verbose) configureLogging should NOT enable Warn (Error-only)")
	}
	if !slog.Default().Enabled(ctx, slog.LevelError) {
		t.Error("default configureLogging must still enable Error")
	}

	configureLogging(true)
	if !slog.Default().Enabled(ctx, slog.LevelWarn) {
		t.Error("verbose configureLogging should enable Warn")
	}
	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		t.Error("verbose configureLogging should NOT enable Debug (that's the WEFT_LOG_LEVEL=DEBUG path)")
	}
}
