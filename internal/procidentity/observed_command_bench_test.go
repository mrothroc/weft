//go:build darwin || linux

package procidentity

import (
	"context"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type stableBenchObserver struct{}

func (stableBenchObserver) BeforeStart(context.Context, string) error               { return nil }
func (stableBenchObserver) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (stableBenchObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	if !e.DrainKnown {
		return &execproc.ProcessObservationError{Reason: "BENCH_DRAIN_UNKNOWN"}
	}
	return nil
}

// The benchmark file is deliberately compatible with the baseline revision.
// Embedding keeps any optional native sampler capability on the candidate.
type stableBenchProbe struct {
	ExecutionProbe
	calls *atomic.Int64
}

func (p stableBenchProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	p.calls.Add(1)
	return p.ExecutionProbe.Census(ctx)
}
func benchCPU(b *testing.B) time.Duration {
	b.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		b.Fatal(err)
	}
	return time.Duration(usage.Utime.Sec+usage.Stime.Sec)*time.Second + time.Duration(usage.Utime.Usec+usage.Stime.Usec)*time.Microsecond
}
func BenchmarkObservedCommandStableTree(b *testing.B) {
	var cpu, total time.Duration
	var calls atomic.Int64
	b.ReportAllocs()
	for range b.N {
		input, release, err := os.Pipe()
		if err != nil {
			b.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish; exit 0")
		cmd.Stdin = input
		execproc.ConfigureCommand(cmd)
		probe := stableBenchProbe{calls: &calls}
		ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, stableBenchObserver{}), probe)
		before := benchCPU(b)
		start := time.Now()
		if err := execproc.StartObserved(ctx, cmd); err != nil {
			cancel()
			_ = input.Close()
			_ = release.Close()
			b.Fatal(err)
		}
		time.Sleep(20 * time.Second)
		_ = release.Close()
		err = execproc.WaitObserved(ctx, cmd)
		cpu += benchCPU(b) - before
		total += time.Since(start)
		cancel()
		_ = input.Close()
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(cpu.Seconds()/total.Seconds(), "cpu-s/obs-s")
	b.ReportMetric(float64(calls.Load())/total.Seconds(), "direct-censuses/obs-s")
}
