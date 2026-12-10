package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// testItem is a sample struct with an ID field for testing.
type testItem struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// testIDer implements the IDer interface.
type testIDer struct {
	code string
	Name string `json:"name"`
}

func (t testIDer) GetID() string { return t.code }

func newTestCmd(outputFlag string) *cobra.Command {
	cmd := &cobra.Command{Use: "test", RunE: func(cmd *cobra.Command, args []string) error { return nil }}
	RegisterOutputFlag(cmd)
	if outputFlag != "" {
		_ = cmd.Flags().Set("output", outputFlag)
	}
	return cmd
}

func TestOutputMode_Constants(t *testing.T) {
	if OutputText != "text" {
		t.Errorf("OutputText = %q, want %q", OutputText, "text")
	}
	if OutputJSON != "json" {
		t.Errorf("OutputJSON = %q, want %q", OutputJSON, "json")
	}
	if OutputID != "id" {
		t.Errorf("OutputID = %q, want %q", OutputID, "id")
	}
}

func TestRegisterOutputFlag(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	RegisterOutputFlag(cmd)

	f := cmd.Flags().Lookup("output")
	if f == nil {
		t.Fatal("--output flag not registered")
	}
	if f.DefValue != "text" {
		t.Errorf("default = %q, want %q", f.DefValue, "text")
	}
	if f.Shorthand != "o" {
		t.Errorf("shorthand = %q, want %q", f.Shorthand, "o")
	}
}

func TestGetOutputMode(t *testing.T) {
	tests := []struct {
		flag string
		want OutputMode
	}{
		{"text", OutputText},
		{"json", OutputJSON},
		{"id", OutputID},
		{"", OutputText}, // default
	}
	for _, tc := range tests {
		cmd := newTestCmd(tc.flag)
		got := GetOutputMode(cmd)
		if got != tc.want {
			t.Errorf("GetOutputMode(%q) = %q, want %q", tc.flag, got, tc.want)
		}
	}
}

func TestFormatter_IsText(t *testing.T) {
	for _, mode := range []string{"text", "json", "id"} {
		cmd := newTestCmd(mode)
		f := NewFormatter(cmd)
		if mode == "text" && !f.IsText() {
			t.Error("IsText() should be true for text mode")
		}
		if mode != "text" && f.IsText() {
			t.Errorf("IsText() should be false for %s mode", mode)
		}
	}
}

func TestFormatter_PrintList_JSON(t *testing.T) {
	cmd := newTestCmd("json")
	f := NewFormatter(cmd)

	items := []testItem{
		{ID: "1", Title: "alpha"},
		{ID: "2", Title: "beta"},
	}

	// Capture stdout
	out := captureStdout(t, func() {
		if err := f.PrintList(items); err != nil {
			t.Fatalf("PrintList: %v", err)
		}
	})

	// Must be valid JSON
	var parsed []testItem
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid JSON output: %v\noutput: %s", err, out)
	}
	if len(parsed) != 2 {
		t.Errorf("got %d items, want 2", len(parsed))
	}
	if parsed[0].ID != "1" || parsed[1].Title != "beta" {
		t.Errorf("unexpected parsed items: %+v", parsed)
	}
}

func TestFormatter_PrintList_ID(t *testing.T) {
	cmd := newTestCmd("id")
	f := NewFormatter(cmd)

	items := []testItem{
		{ID: "abc-1", Title: "alpha"},
		{ID: "abc-2", Title: "beta"},
	}

	out := captureStdout(t, func() {
		if err := f.PrintList(items); err != nil {
			t.Fatalf("PrintList: %v", err)
		}
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), out)
	}
	if lines[0] != "abc-1" || lines[1] != "abc-2" {
		t.Errorf("lines = %v, want [abc-1 abc-2]", lines)
	}
}

func TestFormatter_PrintList_ID_WithIDer(t *testing.T) {
	cmd := newTestCmd("id")
	f := NewFormatter(cmd)

	items := []testIDer{
		{code: "id-x", Name: "one"},
		{code: "id-y", Name: "two"},
	}

	out := captureStdout(t, func() {
		if err := f.PrintList(items); err != nil {
			t.Fatalf("PrintList: %v", err)
		}
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[0] != "id-x" || lines[1] != "id-y" {
		t.Errorf("lines = %v, want [id-x id-y]", lines)
	}
}

func TestFormatter_PrintList_Text_ReturnsErrTextNotHandled(t *testing.T) {
	cmd := newTestCmd("text")
	f := NewFormatter(cmd)

	err := f.PrintList([]testItem{{ID: "1", Title: "alpha"}})
	if err != ErrTextNotHandled {
		t.Errorf("got err = %v, want ErrTextNotHandled", err)
	}
}

func TestFormatter_PrintItem_JSON(t *testing.T) {
	cmd := newTestCmd("json")
	f := NewFormatter(cmd)

	item := testItem{ID: "42", Title: "the answer"}

	out := captureStdout(t, func() {
		if err := f.PrintItem(item); err != nil {
			t.Fatalf("PrintItem: %v", err)
		}
	})

	var parsed testItem
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\noutput: %s", err, out)
	}
	if parsed.ID != "42" || parsed.Title != "the answer" {
		t.Errorf("parsed = %+v, want {42 the answer}", parsed)
	}
}

func TestFormatter_PrintItem_ID(t *testing.T) {
	cmd := newTestCmd("id")
	f := NewFormatter(cmd)

	item := testItem{ID: "42", Title: "the answer"}

	out := captureStdout(t, func() {
		if err := f.PrintItem(item); err != nil {
			t.Fatalf("PrintItem: %v", err)
		}
	})

	if strings.TrimSpace(out) != "42" {
		t.Errorf("output = %q, want %q", strings.TrimSpace(out), "42")
	}
}

func TestFormatter_PrintItem_ID_WithIDer(t *testing.T) {
	cmd := newTestCmd("id")
	f := NewFormatter(cmd)

	item := testIDer{code: "ider-99", Name: "test"}

	out := captureStdout(t, func() {
		if err := f.PrintItem(item); err != nil {
			t.Fatalf("PrintItem: %v", err)
		}
	})

	if strings.TrimSpace(out) != "ider-99" {
		t.Errorf("output = %q, want %q", strings.TrimSpace(out), "ider-99")
	}
}

func TestFormatter_PrintItem_Text_ReturnsErrTextNotHandled(t *testing.T) {
	cmd := newTestCmd("text")
	f := NewFormatter(cmd)

	err := f.PrintItem(testItem{ID: "1"})
	if err != ErrTextNotHandled {
		t.Errorf("got err = %v, want ErrTextNotHandled", err)
	}
}

func TestFormatter_PrintID(t *testing.T) {
	cmd := newTestCmd("json") // mode doesn't matter for PrintID
	f := NewFormatter(cmd)

	out := captureStdout(t, func() {
		if err := f.PrintID("a", "b", "c"); err != nil {
			t.Fatalf("PrintID: %v", err)
		}
	})

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || lines[0] != "a" || lines[1] != "b" || lines[2] != "c" {
		t.Errorf("lines = %v, want [a b c]", lines)
	}
}

func TestFormatter_Done_JSON_WritesStderr(t *testing.T) {
	cmd := newTestCmd("json")
	f := NewFormatter(cmd)
	// Ensure some time passes for a non-zero duration
	f.start = time.Now().Add(-50 * time.Millisecond)

	stderr := captureStderr(t, func() {
		f.Done()
	})

	stderr = strings.TrimSpace(stderr)
	if !strings.HasPrefix(stderr, "[") || !strings.HasSuffix(stderr, "ms]") {
		t.Errorf("stderr = %q, want [Xms] format", stderr)
	}
}

func TestFormatter_Done_ID_WritesStderr(t *testing.T) {
	cmd := newTestCmd("id")
	f := NewFormatter(cmd)
	f.start = time.Now().Add(-10 * time.Millisecond)

	stderr := captureStderr(t, func() {
		f.Done()
	})

	stderr = strings.TrimSpace(stderr)
	if !strings.HasPrefix(stderr, "[") || !strings.HasSuffix(stderr, "ms]") {
		t.Errorf("stderr = %q, want [Xms] format", stderr)
	}
}

func TestFormatter_Done_Text_NoStderr(t *testing.T) {
	cmd := newTestCmd("text")
	f := NewFormatter(cmd)

	stderr := captureStderr(t, func() {
		f.Done()
	})

	if stderr != "" {
		t.Errorf("text mode should not write stderr, got %q", stderr)
	}
}

// captureStdout redirects os.Stdout and returns what was written.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w

	fn()

	_ = w.Close()
	os.Stdout = old

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

// captureStderr redirects os.Stderr and returns what was written.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	fn()

	_ = w.Close()
	os.Stderr = old

	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

// TestFormatter_WritesToCommandStreams proves every Formatter output honours
// cmd.SetOut and cmd.SetErr rather than the process streams.
func TestFormatter_WritesToCommandStreams(t *testing.T) {
	type row struct{ ID string }
	for _, mode := range []string{"json", "id"} {
		t.Run(mode, func(t *testing.T) {
			cmd := newTestCmd(mode)
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			stdout := captureStdout(t, func() {
				f := NewFormatter(cmd)
				if err := f.PrintList([]row{{ID: "a"}}); err != nil {
					t.Fatal(err)
				}
				if err := f.PrintItem(row{ID: "b"}); err != nil {
					t.Fatal(err)
				}
				if err := f.PrintID("c"); err != nil {
					t.Fatal(err)
				}
				f.Done()
			})
			if stdout != "" {
				t.Fatalf("formatter wrote to process stdout: %q", stdout)
			}
			for _, id := range []string{"a", "b", "c"} {
				if !strings.Contains(out.String(), id) {
					t.Fatalf("command output %q lacks %q", out.String(), id)
				}
			}
			if !strings.Contains(errOut.String(), "ms]") {
				t.Fatalf("elapsed footer missing from command error output: %q", errOut.String())
			}
		})
	}
}
