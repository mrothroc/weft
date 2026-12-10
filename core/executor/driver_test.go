package executor

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestEngineDriverInterface(t *testing.T) {
	// Verify MockDriver satisfies EngineDriver at compile time.
	var _ EngineDriver = (*MockDriver)(nil)
}

func TestMockDriverName(t *testing.T) {
	d := &MockDriver{DriverName: "claude"}
	if got := d.Name(); got != "claude" {
		t.Errorf("Name() = %q, want %q", got, "claude")
	}
}

func TestMockDriverCapabilities(t *testing.T) {
	caps := DriverCapabilities{
		SupportsHeadless: true,
		SupportsTimeout:  true,
		SupportedEngines: []string{"claude"},
	}
	d := &MockDriver{Caps: caps}
	got := d.Capabilities()
	if !got.SupportsHeadless {
		t.Error("SupportsHeadless = false, want true")
	}
	if !got.SupportsTimeout {
		t.Error("SupportsTimeout = false, want true")
	}
	if len(got.SupportedEngines) != 1 || got.SupportedEngines[0] != "claude" {
		t.Errorf("SupportedEngines = %v, want [claude]", got.SupportedEngines)
	}
}

func TestEngineDriverHeadless(t *testing.T) {
	t.Run("headless execution completes without TTY", func(t *testing.T) {
		d := &MockDriver{
			DriverName: "claude",
			Caps: DriverCapabilities{
				SupportsHeadless: true,
				SupportsTimeout:  true,
				SupportedEngines: []string{"claude"},
			},
			Result: &ExecuteResult{
				ExitCode:  0,
				Output:    "task completed successfully",
				Artifacts: []string{"main.go", "main_test.go"},
				Duration:  2 * time.Second,
			},
		}

		opts := ExecuteOpts{
			WorkspaceDir: "/tmp/workspace",
			TaskSpec:     json.RawMessage(`{"title":"test task","ac":"it works"}`),
			Headless:     true,
			Timeout:      30 * time.Second,
			Env:          map[string]string{"WEFT_HEADLESS": "1"},
		}

		result, err := d.Execute(context.Background(), opts)
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if result.ExitCode != 0 {
			t.Errorf("ExitCode = %d, want 0", result.ExitCode)
		}
		if result.Output != "task completed successfully" {
			t.Errorf("Output = %q, want %q", result.Output, "task completed successfully")
		}
		if len(result.Artifacts) != 2 {
			t.Errorf("Artifacts = %v, want 2 items", result.Artifacts)
		}
		if result.Duration != 2*time.Second {
			t.Errorf("Duration = %v, want 2s", result.Duration)
		}

		// Verify the mock captured the opts.
		if !d.LastOpts.Headless {
			t.Error("mock did not capture Headless=true")
		}
		if d.LastOpts.WorkspaceDir != "/tmp/workspace" {
			t.Errorf("mock captured WorkspaceDir = %q, want %q", d.LastOpts.WorkspaceDir, "/tmp/workspace")
		}
		if d.CallCount != 1 {
			t.Errorf("CallCount = %d, want 1", d.CallCount)
		}
	})

	t.Run("headless mode with non-zero exit code", func(t *testing.T) {
		d := &MockDriver{
			DriverName: "codex",
			Caps: DriverCapabilities{
				SupportsHeadless: true,
				SupportsTimeout:  true,
				SupportedEngines: []string{"codex"},
			},
			Result: &ExecuteResult{
				ExitCode: 1,
				Output:   "compilation failed",
				Duration: 5 * time.Second,
			},
		}

		opts := ExecuteOpts{
			WorkspaceDir: "/tmp/workspace",
			TaskSpec:     json.RawMessage(`{"title":"failing task"}`),
			Headless:     true,
			Timeout:      30 * time.Second,
		}

		result, err := d.Execute(context.Background(), opts)
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if result.ExitCode != 1 {
			t.Errorf("ExitCode = %d, want 1", result.ExitCode)
		}
	})

	t.Run("headless mode returns error on failure", func(t *testing.T) {
		expectedErr := errors.New("binary not found")
		d := &MockDriver{
			DriverName: "gemini",
			Caps: DriverCapabilities{
				SupportsHeadless: true,
				SupportedEngines: []string{"gemini"},
			},
			Err: expectedErr,
		}

		opts := ExecuteOpts{
			WorkspaceDir: "/tmp/workspace",
			TaskSpec:     json.RawMessage(`{}`),
			Headless:     true,
			Timeout:      10 * time.Second,
		}

		result, err := d.Execute(context.Background(), opts)
		if err == nil {
			t.Fatal("Execute() error = nil, want error")
		}
		if !errors.Is(err, expectedErr) {
			t.Errorf("Execute() error = %v, want %v", err, expectedErr)
		}
		if result != nil {
			t.Errorf("Execute() result = %v, want nil on error", result)
		}
	})

	t.Run("timeout enforcement kills long-running engine", func(t *testing.T) {
		// Use a mock that blocks until context is cancelled.
		d := &MockDriver{
			DriverName: "stdio",
			Caps: DriverCapabilities{
				SupportsHeadless: true,
				SupportsTimeout:  true,
				SupportedEngines: []string{"stdio"},
			},
			ExecuteFunc: func(ctx context.Context, opts ExecuteOpts) (*ExecuteResult, error) {
				// Block until the context deadline fires.
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		opts := ExecuteOpts{
			WorkspaceDir: "/tmp/workspace",
			TaskSpec:     json.RawMessage(`{"title":"slow task"}`),
			Headless:     true,
			Timeout:      50 * time.Millisecond,
		}

		_, err := d.Execute(ctx, opts)
		if err == nil {
			t.Fatal("Execute() should have returned error on timeout")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Execute() error = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("non-headless driver reports capability correctly", func(t *testing.T) {
		d := &MockDriver{
			DriverName: "interactive-tool",
			Caps: DriverCapabilities{
				SupportsHeadless: false,
				SupportsTimeout:  false,
				SupportedEngines: []string{"custom"},
			},
		}

		caps := d.Capabilities()
		if caps.SupportsHeadless {
			t.Error("SupportsHeadless = true, want false for interactive driver")
		}
		if caps.SupportsTimeout {
			t.Error("SupportsTimeout = true, want false for interactive driver")
		}
	})

	t.Run("environment variables are passed through", func(t *testing.T) {
		d := &MockDriver{
			DriverName: "claude",
			Caps: DriverCapabilities{
				SupportsHeadless: true,
				SupportedEngines: []string{"claude"},
			},
			Result: &ExecuteResult{ExitCode: 0, Output: "ok"},
		}

		env := map[string]string{
			"WEFT_HEADLESS":   "1",
			"WEFT_TASK_ID":    "12345",
			"ANTHROPIC_MODEL": "claude-sonnet",
		}
		opts := ExecuteOpts{
			WorkspaceDir: "/tmp/workspace",
			TaskSpec:     json.RawMessage(`{}`),
			Headless:     true,
			Timeout:      10 * time.Second,
			Env:          env,
		}

		_, err := d.Execute(context.Background(), opts)
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}

		if len(d.LastOpts.Env) != 3 {
			t.Errorf("Env has %d entries, want 3", len(d.LastOpts.Env))
		}
		if d.LastOpts.Env["WEFT_HEADLESS"] != "1" {
			t.Errorf("Env[WEFT_HEADLESS] = %q, want %q", d.LastOpts.Env["WEFT_HEADLESS"], "1")
		}
	})
}

func TestMockDriverCallTracking(t *testing.T) {
	d := &MockDriver{
		DriverName: "test",
		Caps:       DriverCapabilities{SupportsHeadless: true},
		Result:     &ExecuteResult{ExitCode: 0, Output: "done"},
	}

	opts := ExecuteOpts{
		WorkspaceDir: "/tmp/a",
		TaskSpec:     json.RawMessage(`{}`),
		Headless:     true,
	}

	for i := 0; i < 3; i++ {
		_, _ = d.Execute(context.Background(), opts)
	}

	if d.CallCount != 3 {
		t.Errorf("CallCount = %d, want 3", d.CallCount)
	}
}

func TestExecuteOptsDefaults(t *testing.T) {
	opts := ExecuteOpts{}
	if opts.Headless {
		t.Error("default Headless should be false")
	}
	if opts.Timeout != 0 {
		t.Errorf("default Timeout = %v, want 0", opts.Timeout)
	}
	if opts.WorkspaceDir != "" {
		t.Errorf("default WorkspaceDir = %q, want empty", opts.WorkspaceDir)
	}
	if opts.Env != nil {
		t.Errorf("default Env = %v, want nil", opts.Env)
	}
}
