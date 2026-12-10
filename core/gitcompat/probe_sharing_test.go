package gitcompat

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/testutil/gitfake"
)

type controlledVersionProbe struct {
	bound        time.Duration
	ready, fired chan struct{}
	input        *os.File
}

func observeVersionProbes(t *testing.T) <-chan controlledVersionProbe {
	t.Helper()
	starts := make(chan controlledVersionProbe, 4)
	previous := runVersionProbe
	t.Cleanup(func() { runVersionProbe = previous })
	runVersionProbe = func(ctx context.Context, spec execproc.Spec) execproc.Result {
		childInput, input, err := os.Pipe()
		if err != nil {
			return execproc.Result{Class: execproc.StartError, Err: err}
		}
		defer func() { _ = childInput.Close() }()
		defer func() { _ = input.Close() }()
		p := controlledVersionProbe{spec.Timeout, make(chan struct{}), make(chan struct{}), input}
		spec.Stdin = childInput
		spec.TimeoutSource = func(time.Duration) <-chan struct{} { return p.fired }
		var once sync.Once
		spec.StderrTee = fireVersionTimer(func() { once.Do(func() { close(p.ready) }) })
		starts <- p
		return previous(ctx, spec)
	}
	return starts
}

func awaitReadyProbe(t *testing.T, ctx context.Context, p controlledVersionProbe) {
	t.Helper()
	select {
	case <-p.ready:
	case <-ctx.Done():
		t.Fatal("version child did not reach readiness")
	}
}

func finishVersionProbe(t *testing.T, p controlledVersionProbe) {
	t.Helper()
	if _, err := io.WriteString(p.input, "finish\n"); err != nil {
		t.Fatal(err)
	}
}

func TestVersionProbeSharesByEffectiveBound(t *testing.T) {
	for _, first := range []time.Duration{2 * time.Second, defaultProbeTimeout} {
		t.Run("first="+first.String(), func(t *testing.T) {
			testVersionProbeSharing(t, first, defaultProbeTimeout+2*time.Second-first, false)
		})
	}
	t.Run("same_effective_bound", func(t *testing.T) {
		testVersionProbeSharing(t, defaultProbeTimeout, defaultProbeTimeout+time.Second, true)
	})
}

func testVersionProbeSharing(t *testing.T, firstBound, secondBound time.Duration, same bool) {
	t.Helper()
	g := gitfake.New(t, "printf ready >&2; read -r release; "+gitfake.Version("2.39.5"), "exit 99")
	starts := observeVersionProbes(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var pending sync.WaitGroup
	defer func() { cancel(); pending.Wait() }()
	call := func(ctx context.Context, bound time.Duration) <-chan error {
		out := make(chan error, 1)
		pending.Go(func() {
			if bound == defaultProbeTimeout {
				out <- Check(ctx, g.Path, "", nil)
			} else {
				out <- CheckWithTimeout(ctx, g.Path, "", nil, bound)
			}
		})
		return out
	}
	firstResult := call(ctx, firstBound)
	var first controlledVersionProbe
	select {
	case first = <-starts:
	case <-ctx.Done():
		t.Fatal("first probe did not start")
	}
	awaitReadyProbe(t, ctx, first)
	waiter := &joinedCheckContext{Context: ctx, joined: make(chan struct{})}
	secondResult := call(waiter, secondBound)
	var second controlledVersionProbe
	select {
	case second = <-starts:
	case <-waiter.joined:
		// Subprocess setup also consults Done, after the hook announces its probe.
		select {
		case second = <-starts:
		default:
		}
	case <-ctx.Done():
		t.Fatal("second caller neither started nor joined a probe")
	}
	if same {
		if second.ready != nil {
			t.Fatalf("equal effective bounds spawned a second child: %s", second.bound)
		}
		finishVersionProbe(t, first)
		if firstErr, secondErr := <-firstResult, <-secondResult; firstErr != nil || secondErr != nil {
			t.Fatalf("shared version verdicts: %v, %v", firstErr, secondErr)
		}
	} else {
		if second.ready == nil {
			t.Fatalf("caller with %s bound joined in-flight %s probe", secondBound, first.bound)
		}
		awaitReadyProbe(t, ctx, second)
		if first.bound != firstBound || second.bound != secondBound {
			t.Fatalf("probe bounds = %s, %s, want %s, %s", first.bound, second.bound, firstBound, secondBound)
		}
		short, long, shortResult, longResult := first, second, firstResult, secondResult
		if first.bound > second.bound {
			short, long, shortResult, longResult = second, first, secondResult, firstResult
		}
		close(short.fired)
		err := <-shortResult
		var facts *DiagnosticError
		if !errors.As(err, &facts) || facts.Status != "deadline" || ctx.Err() != nil {
			t.Fatalf("short probe did not expire independently: %v", err)
		}
		finishVersionProbe(t, long)
		if err := <-longResult; err != nil {
			t.Fatalf("long probe inherited shorter timeout: %v", err)
		}
	}
	// The check with the short bound can use the long probe's complete verdict.
	cached := call(ctx, 2*time.Second)
	select {
	case err := <-cached:
		if err != nil {
			t.Fatal(err)
		}
	case p := <-starts:
		t.Fatalf("completed verdict did not satisfy %s probe", p.bound)
	case <-ctx.Done():
		t.Fatal("cached verdict did not return")
	}
}
