//go:build unix

package weftlocal_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCodeReview_RejectsNonRegularFIFO proves the code.review handler rejects a
// non-regular in-root path (here a FIFO / named pipe) via the pre-read mode
// check rather than falling through to os.ReadFile. Reading a FIFO with no
// writer blocks indefinitely, so without the fail-closed IsRegular guard this
// handler would hang the plugin process (an unbounded-read / hang DoS reachable
// by any caller with filesystem write access inside the approved review root).
//
// The review runs in a goroutine bounded by a timeout: a regression (guard
// removed → os.ReadFile blocks on the writer-less FIFO) surfaces as a clean
// test failure here instead of hanging the whole suite. os.Stat on a FIFO
// returns immediately, so the passing path completes well within the deadline.
func TestCodeReview_RejectsNonRegularFIFO(t *testing.T) {
	root := t.TempDir()
	// Name it with a .go suffix so the path is otherwise an ordinary review
	// candidate — the rejection must come from the file's MODE, not its name.
	fifo := filepath.Join(root, "pipe.go")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	p := newCodeReviewPlugin(t, root, nil)

	body, err := json.Marshal(map[string]any{
		"action":     "review",
		"code_files": fifo,
		"guidance":   "non-regular files must be rejected before read",
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}

	type outcome struct {
		res json.RawMessage
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, reqErr := p.HandleRequest(context.Background(), "code", body)
		done <- outcome{res, reqErr}
	}()

	select {
	case got := <-done:
		if got.err == nil {
			t.Fatalf("expected non-regular FIFO path to be rejected, got success: %s", got.res)
		}
		if !strings.Contains(got.err.Error(), "regular file") {
			t.Fatalf("rejection should name the non-regular-file class, got: %v", got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("code.review blocked on a writer-less FIFO: the pre-read regular-file guard is missing and os.ReadFile hung")
	}
}
