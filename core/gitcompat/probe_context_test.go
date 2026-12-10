package gitcompat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/testutil/gitfake"
	"wefthq.dev/weft/core/testutil/observefake"
)

func TestVersionProbeDoesNotObserveLaunch(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.36.0"), "exit 99")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx, observer := observefake.WithContext(ctx)
	err := Check(ctx, g.Path, "", nil)
	observer.AssertUnused(t)
	if err != nil {
		t.Fatal(err)
	}
	if got := g.Args(t); len(got) != 1 || got[0] != "--version" {
		t.Fatalf("probe did not succeed: %v", got)
	}
}

const blockedVersion = "printf ready; read -r release"

type fireVersionTimer func()

func (fire fireVersionTimer) Write(p []byte) (int, error) {
	fire()
	return len(p), nil
}

// Arm the real execproc timer path only when the fake Git reaches its read.
func controlVersionProbeTimeout(t *testing.T, want time.Duration) (restore func()) {
	t.Helper()
	previous := runVersionProbe
	restore = func() { runVersionProbe = previous }
	t.Cleanup(restore)
	runVersionProbe = func(ctx context.Context, spec execproc.Spec) execproc.Result {
		t.Helper()
		if spec.Timeout != want {
			t.Errorf("version subprocess bound = %s, want %s", spec.Timeout, want)
		}
		fired := make(chan struct{})
		var once sync.Once
		// Use an OS pipe for stdin so exec.Cmd does not need a copy goroutine
		// blocked on a Go reader when the subprocess is killed.
		childInput, hold, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = childInput.Close() }()
		defer func() { _ = hold.Close() }()
		spec.Stdin = childInput
		spec.TimeoutSource = func(time.Duration) <-chan struct{} { return fired }
		spec.StdoutTee = fireVersionTimer(func() { once.Do(func() { close(fired) }) })
		return previous(ctx, spec)
	}
	return restore
}

func TestVersionProbeCallerTimeout(t *testing.T) {
	g := gitfake.New(t, blockedVersion, "exit 99")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	bound := 100 * time.Millisecond
	controlVersionProbeTimeout(t, bound)
	err := CheckWithTimeout(ctx, g.Path, "", nil, bound)
	assertVersionProbeTimedOut(t, ctx, err)
}

func TestVersionProbeCallerTimeoutCapped(t *testing.T) {
	g := gitfake.New(t, blockedVersion, "exit 99")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	controlVersionProbeTimeout(t, defaultProbeTimeout)
	err := CheckWithTimeout(ctx, g.Path, "", nil, 30*time.Second)
	assertVersionProbeTimedOut(t, ctx, err)
}

func assertVersionProbeTimedOut(t *testing.T, ctx context.Context, err error) {
	t.Helper()
	var requirement *RequirementError
	var facts *DiagnosticError
	if ctx.Err() != nil || !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" || !errors.As(err, &facts) || facts.Status != "deadline" {
		t.Fatalf("version subprocess did not reach its own deadline: %v, caller=%v", err, ctx.Err())
	}
}

func TestVersionProbeExpiredBudget(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.36.0"), "exit 99")
	var requirement *RequirementError
	if err := CheckWithTimeout(t.Context(), g.Path, "", nil, 0); !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" {
		t.Fatalf("expired budget: %v", err)
	}
	if got := g.Args(t); len(got) != 0 {
		t.Fatalf("expired budget started probe: %v", got)
	}
	// No observation occurred, so this budget failure must not poison the cache.
	if err := Check(t.Context(), g.Path, "", nil); err != nil {
		t.Fatal(err)
	}
}

// Changing only a marker (not the executable) must allow recovery from transient
// timeout/signal failures in a long-lived process.
func TestTransientVersionProbeIsNotCached(t *testing.T) {
	for _, tc := range []struct{ name, first string }{
		{"timeout", blockedVersion},
		{"signal", "kill -TERM $$"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			g := gitfake.New(t, "if [ ! -f fast ]; then "+tc.first+"; fi\n"+gitfake.Version("2.36.0"), "exit 99")
			before, err := os.Stat(g.Path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			bound := 100 * time.Millisecond
			if tc.name == "timeout" {
				restore := controlVersionProbeTimeout(t, bound)
				err = CheckWithTimeout(ctx, g.Path, dir, nil, bound)
				restore()
			} else {
				err = CheckWithTimeout(ctx, g.Path, dir, nil, bound)
			}
			var requirement *RequirementError
			if !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" || ctx.Err() != nil {
				t.Fatalf("first verdict: %v, caller=%v", err, ctx.Err())
			}
			if err := os.WriteFile(filepath.Join(dir, "fast"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(g.Path)
			if err != nil {
				t.Fatal(err)
			}
			if !sameIdentity(before, after) {
				t.Fatal("fake executable identity changed")
			}
			if err := CheckWithTimeout(ctx, g.Path, dir, nil, 2*time.Second); err != nil {
				t.Fatalf("transient failure cached: %v", err)
			}
			// Successful recovery is still a cacheable binary verdict.
			if err := Check(ctx, g.Path, dir, nil); err != nil {
				t.Fatal(err)
			}
			if got := g.Args(t); len(got) != 2 {
				t.Fatalf("want two probes then cache hit: %v", got)
			}
		})
	}
}

func TestCompletedProbeRefusalIsCached(t *testing.T) {
	for _, tc := range []struct{ name, first, reason string }{
		{"nonzero", "exit 7", "version_probe_failed"},
		{"unparseable", gitfake.Print("unknown\n"), "unparseable_version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gitfake.New(t, tc.first, "exit 99")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for range 2 {
				var requirement *RequirementError
				if err := Check(ctx, g.Path, "", nil); !errors.As(err, &requirement) || requirement.Reason != tc.reason {
					t.Fatalf("completed refusal: %v", err)
				}
			}
			if got := g.Args(t); len(got) != 1 {
				t.Fatalf("completed refusal not cached: %v", got)
			}
		})
	}
}
