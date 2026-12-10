package gitcompat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/testutil/gitfake"
)

func TestRequirementControls(t *testing.T) {
	for _, tc := range []struct{ version, reason, found string }{
		{"2.35.0", "too_old", "2.35.0"}, {"2.35.9", "too_old", "2.35.9"}, {"1.99.0", "too_old", "1.99.0"},
		{"2.36.0", "", ""}, {"2.36.1", "", ""}, {"2.39.5 (Apple Git-154)", "", ""}, {"2.39.5.windows.1", "", ""}, {"3.0.0", "", ""},
	} {
		t.Run(tc.version, func(t *testing.T) {
			g := gitfake.New(t, gitfake.Version(tc.version), "exit 0")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := Check(ctx, g.Path, "", nil)
			if tc.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var e *RequirementError
			if !errors.As(fmt.Errorf("wrapped: %w", err), &e) || e.Reason != tc.reason || e.FoundVersion != tc.found || e.RequiredVersion != "2.36.0" {
				t.Fatalf("wrong refusal: %#v %v", e, err)
			}
			for _, s := range []string{tc.found, "2.36.0", "Install"} {
				if !strings.Contains(err.Error(), s) {
					t.Fatal(err)
				}
			}
		})
	}
}
func TestProbeReasons(t *testing.T) {
	for _, tc := range []struct{ body, reason string }{
		{gitfake.Print(""), "unparseable_version"}, {gitfake.Print("secret\n"), "unparseable_version"},
		{gitfake.Print("git version 2.39.5\nsecret\n"), "unparseable_version"},
		{gitfake.Print(strings.Repeat("x", 4096)), "unparseable_version"},
		{"echo secret >&2; exit 1", "version_probe_failed"},
		{"kill -TERM $$", "version_probe_failed"},
	} {
		t.Run(tc.reason+tc.body[:1], func(t *testing.T) {
			g := gitfake.New(t, tc.body, "exit 0")
			err := Check(t.Context(), g.Path, "", nil)
			var e *RequirementError
			if !errors.As(err, &e) || e.Reason != tc.reason || e.FoundVersion != "unknown" || e.RequiredVersion != "2.36.0" {
				t.Fatalf("%#v %v", e, err)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), g.Path) {
				t.Fatal(err)
			}
		})
	}
}
func TestIdentityCache(t *testing.T) {
	for _, version := range []string{"2.36.0", "2.35.0"} {
		t.Run(version, func(t *testing.T) {
			g := gitfake.New(t, gitfake.Version(version), "exit 0")
			var wg sync.WaitGroup
			for range 12 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					err := Check(t.Context(), g.Path, "", nil)
					if (err == nil) != (version == "2.36.0") {
						t.Errorf("verdict %v", err)
					}
				}()
			}
			wg.Wait()
			if got := g.Args(t); len(got) != 1 || got[0] != "--version" {
				t.Fatalf("probes %v", got)
			}
			replacement := gitfake.New(t, gitfake.Version("2.35.9"), "exit 0")
			// Preserve the log location while replacing the inode at the original path.
			replacement.Log = g.Log
			replacement.Write(t, gitfake.Version("2.35.9"), "exit 0")
			if err := os.Rename(replacement.Path, g.Path); err != nil {
				t.Fatal(err)
			}
			var e *RequirementError
			if err := Check(t.Context(), g.Path, "", nil); !errors.As(err, &e) || e.FoundVersion != "2.35.9" {
				t.Fatalf("replacement verdict: %v", err)
			}
			if len(g.Args(t)) != 2 {
				t.Fatal(g.Args(t))
			}
			other := gitfake.New(t, gitfake.Version("2.36.0"), "exit 0")
			if err := Check(t.Context(), other.Path, "", nil); err != nil {
				t.Fatal(err)
			}
			if len(other.Args(t)) != 1 {
				t.Fatal(other.Args(t))
			}
		})
	}
}
func TestSymlinkIdentity(t *testing.T) {
	a := gitfake.New(t, gitfake.Version("2.36.0"), "exit 0")
	b := gitfake.New(t, gitfake.Version("2.35.0"), "exit 0")
	link := filepath.Join(t.TempDir(), "git")
	if err := os.Symlink(a.Path, link); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), link, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.Path, link); err != nil {
		t.Fatal(err)
	}
	var e *RequirementError
	if err := Check(t.Context(), link, "", nil); !errors.As(err, &e) {
		t.Fatal(err)
	}
	if len(a.Args(t)) != 1 || len(b.Args(t)) != 1 {
		t.Fatal("retarget not probed")
	}
}
func TestUnavailableAndCancellation(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.36.0"), "exit 0")
	if err := os.Chmod(g.Path, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{g.Path, g.Path + "missing"} {
		err := Check(t.Context(), path, "", nil)
		if err != nil {
			t.Fatalf("changed unavailable policy: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Check(ctx, g.Path, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	slow := gitfake.New(t, "exec /bin/sleep 30", "exit 0")
	ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := Check(ctx, slow.Path, "", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestVersionStderrDoesNotReplaceVersion(t *testing.T) {
	// Launcher/wrapper diagnostics may be verbose even when --version succeeds.
	// Parse stdout only; discard bounded stderr without interpreting its text.
	g := gitfake.New(t, gitfake.Print(strings.Repeat("diagnostic", 100))+" >&2\n"+gitfake.Version("2.36.0"), "exit 0")
	if err := Check(t.Context(), g.Path, "", nil); err != nil {
		t.Fatal(err)
	}
}

func TestUnavailableIsNotVerdictOrCached(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.35.0"), "exit 99")
	// Mode is deliberately outside the cache identity. Repairing permissions
	// keeps device/inode, size and mtime, so an accidental nil cache is detectable.
	if err := os.Chmod(g.Path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), g.Path, "", nil); err != nil {
		t.Fatalf("unavailable is not a checker verdict: %v", err)
	}
	if err := os.Chmod(g.Path, 0700); err != nil {
		t.Fatal(err)
	}
	var requirement *RequirementError
	if err := Check(t.Context(), g.Path, "", nil); !errors.As(err, &requirement) || requirement.Reason != "too_old" {
		t.Fatalf("unavailable outcome cached: %v", err)
	}
	if len(g.Args(t)) != 1 {
		t.Fatal(g.Args(t))
	}
}

func TestProbeOwnTimeoutWithLiveCaller(t *testing.T) {
	g := gitfake.New(t, blockedVersion, "exit 99")
	controlVersionProbeTimeout(t, defaultProbeTimeout)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	err := Check(ctx, g.Path, "", nil)
	var requirement *RequirementError
	if ctx.Err() != nil {
		t.Fatalf("caller deadline expired: %v", ctx.Err())
	}
	if !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" || requirement.FoundVersion != "unknown" || requirement.RequiredVersion != "2.36.0" || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Fatalf("own timeout misclassified: %#v %v", requirement, err)
	}
}

type joinedCheckContext struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func (c *joinedCheckContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.joined) })
	return c.Context.Done()
}

func TestSharedProbeCancellationDoesNotCancelLiveWaiter(t *testing.T) {
	g := gitfake.New(t, "if [ ! -e \"$0.ready\" ]; then : > \"$0.ready\"; exec /bin/sleep 30; fi\n"+gitfake.Version("2.36.0"), "exit 0")
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	owner, cancel := context.WithCancel(ctx)
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- Check(owner, g.Path, "", nil) }()
	for {
		if _, err := os.Stat(g.Path + ".ready"); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	waiting := &joinedCheckContext{Context: ctx, joined: make(chan struct{})}
	second := make(chan error, 1)
	go func() { second <- Check(waiting, g.Path, "", nil) }()
	select {
	case <-waiting.joined:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("owner: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("live caller inherited another context's failure: %v", err)
	}
	if len(g.Args(t)) != 2 {
		t.Fatalf("interrupted probe was cached: %v", g.Args(t))
	}
}

func TestCachedRefusalDoesNotMaskUnavailableExecutable(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.35.0"), "exit 99")
	var requirement *RequirementError
	if err := Check(t.Context(), g.Path, "", nil); !errors.As(err, &requirement) {
		t.Fatal(err)
	}
	if err := os.Chmod(g.Path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), g.Path, "", nil); err != nil {
		t.Fatalf("cached verdict masked unavailable executable: %v", err)
	}
	if err := os.Chmod(g.Path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), g.Path, "", nil); !errors.As(err, &requirement) {
		t.Fatal(err)
	}
	if len(g.Args(t)) != 1 {
		t.Fatalf("same identity was unnecessarily re-probed: %v", g.Args(t))
	}
}

func TestProbeStartFailureIsNotCached(t *testing.T) {
	g, interpreter := gitfake.MissingInterpreter(t, gitfake.Version("2.35.0"), "exit 99")
	if err := Check(t.Context(), g.Path, "", nil); err != nil {
		t.Fatalf("start failure became verdict: %v", err)
	}
	// Repair the interpreter, leaving every Git identity field unchanged.
	if err := os.Symlink("/bin/sh", interpreter); err != nil {
		t.Fatal(err)
	}
	var requirement *RequirementError
	if err := Check(t.Context(), g.Path, "", nil); !errors.As(err, &requirement) || requirement.Reason != "too_old" {
		t.Fatalf("probe start failure was cached: %v", err)
	}
	if len(g.Args(t)) != 1 {
		t.Fatal(g.Args(t))
	}
}
