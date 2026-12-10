//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
)

var captureProfileBase uint64
var captureProfilePeak atomic.Uint64

func configureCaptureAllocationProfile() {
	if os.Getenv("WEFT_CAPTURE_ALLOCATION_PROFILE") != "1" {
		return
	}
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	captureProfileBase = stats.HeapAlloc
	captureProfilePeak.Store(stats.HeapAlloc)
	collectorBeforeRead = func(int) int {
		var current runtime.MemStats
		runtime.ReadMemStats(&current)
		for {
			old := captureProfilePeak.Load()
			if current.HeapAlloc <= old || captureProfilePeak.CompareAndSwap(old, current.HeapAlloc) {
				break
			}
		}
		return 32 << 10
	}
}
func captureAllocationCompleted() {
	if os.Getenv("WEFT_CAPTURE_ALLOCATION_PROFILE") == "1" {
		_, _ = fmt.Fprintf(os.NewFile(12, "capture-profile"), "HEAP %d %d\n", captureProfileBase, captureProfilePeak.Load())
	}
}
func TestCaptureAllocationChild(t *testing.T) {
	if os.Getenv("WEFT_CAPTURE_ALLOCATION_PROFILE") != "1" {
		return
	}
	control := os.NewFile(3, "profile")
	original := captureCollectorCommand
	captureCollectorCommand = func(exe, path string) *exec.Cmd {
		cmd := original(exe, path)
		cmd.ExtraFiles = []*os.File{control}
		return cmd
	}
	c, err := startCapture(os.Getenv("WEFT_STRUCTURED_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var active []*logsink.CaptureWriter
	for n := 0; n < logsink.CaptureStreamLimit; n++ {
		writer, e := c.client.OpenOwned("plugin")
		if e != nil {
			var capacity *logsink.CaptureCapacityError
			if !errors.As(e, &capacity) || len(active) == 0 {
				_, _ = fmt.Fprintf(control, "BUDGET_MISSING_TYPED_REFUSAL active=%d\n", len(active))
				t.Fatalf("budget did not refuse with capacity classification: active=%d %v", len(active), e)
			}
			break
		}
		active = append(active, writer)
		if _, e = writer.Write([]byte(strings.Repeat("Q", 32767))); e != nil {
			t.Fatal(e)
		}
	}
	if len(active) == logsink.CaptureStreamLimit {
		t.Fatal("live-stream budget never refused before protocol limit")
	}
	// Refresh through the next inventory epoch that cannot fit with live
	// sources. Its typed refusal must precede publication and preserve old carry.
	refused := false
	for epoch := 0; epoch < 16; epoch++ {
		prefix := fmt.Sprintf("capture-epoch-%02d-", epoch)
		err = c.client.Register([]string{prefix + strings.Repeat("R", 32768-len(prefix))})
		if err != nil {
			var unsafe *redaction.UnsafeSecretError
			if !errors.As(err, &unsafe) || unsafe.Reason != "inventory_limit" {
				_, _ = fmt.Fprintln(control, "INVENTORY_REFUSAL_KIND_INVALID")
				t.Fatalf("projected inventory refusal not typed: %v", err)
			}
			refused = true
			break
		}
	}
	if !refused {
		_, _ = fmt.Fprintln(control, "INVENTORY_LIMIT_BYPASSED")
		t.Fatal("projected live inventory never refused")
	}
	for _, writer := range active {
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(control, "COLLECTOR_USAGE %+v\n", c.cmd.ProcessState.SysUsage())
}
func TestCaptureAllocationBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.log")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^TestCaptureAllocationChild$")
	child.ExtraFiles = []*os.File{w}
	child.Env = append(cleanLogFixtureEnv(), "WEFT_CAPTURE_ALLOCATION_PROFILE=1", "WEFT_STRUCTURED_PATH="+path, "WEFT_API_TOKEN="+strings.Repeat("Q", 32768))
	if out, err := child.CombinedOutput(); err != nil {
		b, _ := os.ReadFile(path)
		_ = w.Close()
		profile, _ := io.ReadAll(r)
		t.Fatalf("capture allocation fixture: %v %s %s controls=%s", err, out, b, profile)
	}
	_ = w.Close()
	profile, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	var base, peak uint64
	if _, err = fmt.Fscanf(bytes.NewReader(profile), "HEAP %d %d", &base, &peak); err != nil {
		t.Fatalf("collector heap profile missing: %s %v", profile, err)
	}
	t.Logf("%s %s/%s; load=max-length repeated literal, all budget-admitted active streams, retained prefixes and inventory refresh; collector HeapAlloc baseline=%d sampled peak=%d delta=%d; worker process usage=%+v", runtime.Version(), runtime.GOOS, runtime.GOARCH, base, peak, peak-base, child.ProcessState.SysUsage())
	t.Logf("collector profile: %s", profile)
	if peak < base || peak-base >= 64<<20 {
		t.Fatalf("collector capture heap exceeded budget: %d - %d", peak, base)
	}
}
