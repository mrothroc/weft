//go:build darwin || linux

package cliexec

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
)

type captureFlushWriter struct {
	io.Writer
	tee io.Writer
}

func (w captureFlushWriter) Close() error {
	_, e := io.WriteString(w.tee, "transform-finish\n")
	return e
}

// captureRegistrationRuns keeps each in-process run's token new. redaction.Issued
// retains admitted values until process exit and admits only unseen ones, so a
// repeated token never reaches the admission barrier and -count>1 sees no ADD_SECRET.
var captureRegistrationRuns atomic.Uint64

// The actual child must not start before its credential is acknowledged. Its
// stdout/stderr copy pipes keep distinct logical IDs through transform Close.
func TestRunCaptureRegistrationBeforeChildLaunch(t *testing.T) {
	token := "capture-launch-registration-token-" + strconv.FormatUint(captureRegistrationRuns.Add(1), 10)
	dr, dw := io.Pipe()
	ar, aw := io.Pipe()
	client := logsink.NewCaptureClient(dw, ar)
	defer func() { _ = client.Disconnect() }()
	defer func() { _ = dr.Close() }()
	defer func() { _ = aw.Close() }()
	restore := logsink.InstallCapture(client)
	defer restore()
	barrier := redaction.InstallAdmissionBarrier(client.Register)
	defer barrier()
	received := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var mu sync.Mutex
	var frames []logsink.CaptureFrame
	peerDone := make(chan struct{})
	defer func() { unblock(); _ = dw.Close(); <-peerDone }()
	go func() {
		defer close(peerDone)
		r := wire.NewReader(dr)
		w := logsink.NewCaptureFrameWriter(aw)
		for {
			raw, e := r.ReadFrame()
			if e != nil {
				return
			}
			var f logsink.CaptureFrame
			if json.Unmarshal(raw, &f) != nil {
				return
			}
			mu.Lock()
			frames = append(frames, f)
			mu.Unlock()
			if f.Op == "ADD_SECRET" {
				close(received)
				<-release
			}
			if f.Op == "OPEN" || f.Op == "ADD_SECRET" {
				if w.WriteFrame(logsink.CaptureAck{Sequence: f.Sequence, Status: "OK"}) != nil {
					return
				}
			}
		}
	}()
	marker := filepath.Join(t.TempDir(), "started")
	done := make(chan error, 1)
	go func() {
		result := Run(t.Context(), Invocation{Binary: "/bin/sh", Args: []string{"-c", `printf started > "$1"; printf 'out\n'; printf 'err\n' >&2`, "capture-child", marker}, TaskToken: token, StdoutTee: os.Stdout, StderrTee: os.Stderr, StdoutTransform: func(capture, tee io.Writer) io.Writer {
			return captureFlushWriter{Writer: io.MultiWriter(capture, tee), tee: tee}
		}})
		done <- result.Err
	}()
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		if _, e := os.Stat(marker); e == nil {
			t.Fatal("child created output before credential registration")
		}
		t.Fatal("registration did not precede launch")
	}
	// The gate stays withheld while a real launch would create the marker.
	select {
	case e := <-done:
		t.Fatalf("launch bypassed ACK: %v", e)
	case <-time.After(40 * time.Millisecond):
	}
	if _, e := os.Stat(marker); !os.IsNotExist(e) {
		t.Fatalf("child launched before registration ACK: %v", e)
	}
	unblock()
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not complete after ACK")
	}
	if _, e := os.Stat(marker); e != nil {
		t.Fatal(e)
	}
	_ = client.StopWrites()
	<-peerDone
	mu.Lock()
	defer mu.Unlock()
	sources := map[uint64]string{}
	closed := map[uint64]bool{}
	out, errout, flushed := false, false, false
	for _, f := range frames {
		switch f.Op {
		case "OPEN":
			sources[f.ID] = f.Source
		case "CLOSE":
			closed[f.ID] = true
		case "DATA":
			if closed[f.ID] {
				t.Fatal("owned capture closed before transform finished")
			}
			if sources[f.ID] == "engine.stdout" {
				if string(f.Data) == "out\n" {
					out = true
				}
				if string(f.Data) == "transform-finish\n" {
					flushed = true
				}
			}
			if sources[f.ID] == "engine.stderr" && string(f.Data) == "err\n" {
				errout = true
			}
		}
	}
	if len(sources) != 2 || !out || !errout || !flushed {
		t.Fatalf("child streams not independently captured: sources=%v out=%t err=%t flush=%t", sources, out, errout, flushed)
	}
}
