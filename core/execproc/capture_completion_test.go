package execproc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

// An absent receipt is unknown, just like its zero value.
func completionReceipt(result Result) bool {
	field := reflect.ValueOf(result).FieldByName("StderrComplete")
	return field.IsValid() && field.Kind() == reflect.Bool && field.Bool()
}

func TestRunCaptureCompletionCleanExit(t *testing.T) {
	result := Run(context.Background(), Spec{
		Binary:          writeScript(t, "printf 'causal-marker\\n' >&2\nexit 23\n"),
		MaxCaptureBytes: 256,
	})
	if result.Class != ExitError || result.ExitCode != 23 || result.Stderr != "causal-marker\n" || result.StderrTruncated {
		t.Fatalf("complete exit control: %#v", result)
	}
	if !completionReceipt(result) {
		t.Fatal("complete exit-23 stderr has no positive EOF receipt")
	}
}

func TestCaptureCompletionDefaultUnknown(t *testing.T) {
	if completionReceipt(Result{Stderr: "unproven excerpt"}) {
		t.Fatal("a synthetic result manufactured a completion receipt")
	}
}

type captureFailWriter struct{ err error }

func (w captureFailWriter) Write([]byte) (int, error) { return 0, w.err }

type captureFailReader struct{ err error }

func (r captureFailReader) Read([]byte) (int, error) { return 0, r.err }

type captureShortWriter struct{}

func (captureShortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestCaptureCompletionCopyContract(t *testing.T) {
	for _, limit := range []int64{0, 3, -1, 99} {
		var tee bytes.Buffer
		c := NewCapture(limit, &tee)
		n, err := c.ReadFrom(strings.NewReader("abcdef"))
		if err != nil || n != 6 || !c.Complete() || tee.String() != "abcdef" {
			t.Fatalf("copy/tee contract: limit=%d n=%d err=%v complete=%t tee=%q", limit, n, err, c.Complete(), tee.String())
		}
		want := "abcdef"
		if limit == 3 {
			want = "abc"
		}
		if limit < 0 {
			want = ""
		}
		if c.String() != want || c.Truncated() != (limit != 0 && limit < 6) {
			t.Fatalf("prefix contract: limit=%d capture=%q overflow=%t", limit, c.String(), c.Truncated())
		}
	}
	for _, text := range []string{"", "causal-marker"} {
		c := NewCapture(256, nil)
		if _, err := c.ReadFrom(strings.NewReader(text)); err != nil || !c.Complete() || c.String() != text {
			t.Fatalf("natural EOF: %v %#v", err, c)
		}
	}
	sentinel := errors.New("fixture copy failure")
	for _, tc := range []struct {
		reader io.Reader
		tee    io.Writer
		want   error
	}{
		{captureFailReader{sentinel}, nil, sentinel},
		{strings.NewReader("payload"), captureFailWriter{sentinel}, sentinel},
		{strings.NewReader("payload"), captureShortWriter{}, io.ErrShortWrite},
	} {
		c := NewCapture(3, tc.tee)
		if _, err := c.ReadFrom(tc.reader); !errors.Is(err, tc.want) || c.Complete() {
			t.Fatalf("failed copy authorized excerpt: err=%v complete=%t", err, c.Complete())
		}
	}
}

func TestCaptureCompletionRequiresWitness(t *testing.T) {
	c := NewCapture(256, nil)
	if _, err := io.Copy(c, strings.NewReader("writer-to bypass")); err != nil {
		t.Fatal(err)
	}
	if c.Complete() || c.String() != "writer-to bypass" {
		t.Fatal("optimized source bypass manufactured EOF")
	}
	r, w := io.Pipe()
	c = NewCapture(256, nil)
	done := make(chan error, 1)
	go func() { _, err := c.ReadFrom(r); done <- err }()
	if _, err := w.Write([]byte("held")); err != nil {
		t.Fatal(err)
	}
	if c.Complete() {
		t.Fatal("live pipe manufactured EOF")
	}
	if err := r.CloseWithError(io.ErrClosedPipe); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if err := <-done; !errors.Is(err, io.ErrClosedPipe) || c.Complete() {
		t.Fatalf("forced close authorized EOF: %v", err)
	}
}
