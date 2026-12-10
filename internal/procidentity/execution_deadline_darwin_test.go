//go:build darwin

package procidentity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

type quietCensusSource struct{}

func (quietCensusSource) Snapshot(context.Context, []execproc.ProcessCensusScope) (execproc.ProcessCensusSnapshot, error) {
	return quietCensusSource{}, nil
}
func (quietCensusSource) Census(_ context.Context, scope execproc.ProcessCensusScope) ([]execproc.ProcessIdentity, error) {
	return []execproc.ProcessIdentity{scope.Leader}, nil
}

type deadlineFetchProbe struct {
	blockRead bool
	sampler   *execproc.ProcessCensusSampler
	entered   chan context.Context
	release   chan struct{}
	workers   sync.WaitGroup
}

func (p *deadlineFetchProbe) ProcessCensusSampler() *execproc.ProcessCensusSampler { return p.sampler }
func (*deadlineFetchProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture-birth"}, nil
}
func (p *deadlineFetchProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	return p.CensusWithDiagnostics(ctx, nil)
}
func (p *deadlineFetchProbe) CensusWithDiagnostics(ctx context.Context, r *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, error) {
	p.workers.Add(1)
	defer p.workers.Done()
	return darwinCensus(ctx, r, func(ctx context.Context) ([]unix.KinfoProc, error) {
		return fetchDarwinProcessList(ctx, func(buf []unix.KinfoProc) (uintptr, error) {
			if (buf != nil) == p.blockRead {
				p.entered <- ctx
				<-p.release
				return unix.SizeofKinfoProc, nil
			}
			return unix.SizeofKinfoProc, nil
		}, r)
	}, darwinProcessSnapshot, darwinProcessProjection)
}

func TestDarwinCensusDualDeadline(t *testing.T) {
	for _, blockRead := range []bool{false, true} {
		t.Run(map[bool]string{false: "query", true: "read"}[blockRead], func(t *testing.T) {
			runCensusDualDeadline(t, blockRead)
		})
	}
}

func runCensusDualDeadline(t *testing.T, blockRead bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	probe := &deadlineFetchProbe{blockRead: blockRead, sampler: execproc.NewProcessCensusSampler(quietCensusSource{}), entered: make(chan context.Context, 2), release: make(chan struct{})}
	var release sync.Once
	unblock := func() { release.Do(func() { close(probe.release) }) }
	defer unblock()
	observer := &hostDiagnosticObserver{}
	observed := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rd.Close(); err != nil {
			t.Errorf("close command input reader: %v", err)
		}
	})
	writerClosed := false
	closeWriter := func() {
		if writerClosed {
			return
		}
		writerClosed = true
		if err := wr.Close(); err != nil {
			t.Errorf("close command input writer: %v", err)
		}
	}
	t.Cleanup(closeWriter)
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "read finish; exit 0")
	cmd.Stdin = rd
	execproc.ConfigureCommand(cmd)
	joined := false
	defer func() {
		if cmd.Process != nil && !joined {
			unblock()
			cancel()
			_ = execproc.WaitObserved(observed, cmd)
		}
	}()
	started := make(chan error, 1)
	go func() { started <- execproc.StartObserved(observed, cmd) }()
	awaitEntry := func() context.Context {
		t.Helper()
		select {
		case c := <-probe.entered:
			return c
		case <-ctx.Done():
			t.Fatal("query never entered")
			return nil
		}
	}
	first := awaitEntry()
	<-first.Done()
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	closeWriter()
	waited := make(chan error, 1)
	go func() { waited <- execproc.WaitObserved(observed, cmd) }()
	second := awaitEntry()
	if first == second {
		t.Fatal("proof calls reused the same context")
	}
	<-second.Done()
	select {
	case err = <-waited:
		joined = true
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) || observer.e.DrainKnown || observation.InitialSample == nil || observation.PostJoinSample == nil {
		t.Fatalf("dual failure lost: %v %+v", err, observer.e)
	}
	for _, d := range []*execproc.InitialSampleDiagnostic{observation.InitialSample, observation.PostJoinSample} {
		phase := execproc.CensusAcquisitionQuery
		if blockRead {
			phase = execproc.CensusAcquisitionRead
		}
		if d.Probe == nil || d.Probe.Version != 2 || d.Probe.PhaseValid&(3<<(2*phase)) != 1<<(2*phase) || d.RetryCount == nil || *d.RetryCount != 0 {
			t.Fatalf("pending query not attributed: %+v", d)
		}
	}
	if !strings.Contains(observer.e.Reason, "initial_sample_error=1") || !strings.Contains(observer.e.Reason, "post_join_sample_error=1") {
		t.Fatal(observer.e.Reason)
	}
	before, _ := json.Marshal(observer.e)
	unblock()
	returned := make(chan struct{})
	go func() { probe.workers.Wait(); close(returned) }()
	select {
	case <-returned:
	case <-ctx.Done():
		t.Fatal("abandoned queries did not return")
	}
	after, _ := json.Marshal(observer.e)
	if string(before) != string(after) {
		t.Fatal("late query changed the frozen receipt")
	}
}
