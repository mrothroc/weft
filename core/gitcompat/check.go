package gitcompat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// RequirementError refuses an unsupported or unidentifiable runnable Git.
// Messages deliberately exclude paths, stderr and raw version output.
type RequirementError struct{ FoundVersion, RequiredVersion, Reason string }

func (e *RequirementError) Error() string {
	return fmt.Sprintf("Git %s found; Git >= %s required (%s). Install or select Git >= %s on PATH that reports a supported version with git --version.", e.FoundVersion, e.RequiredVersion, e.Reason, e.RequiredVersion)
}
func refusal(reason, found string) error { return &RequirementError{found, MinimumVersion, reason} }

type cachedCheck struct {
	info   os.FileInfo
	bound  time.Duration
	cached bool
	done   chan struct{}
	err    error
	// version is the accepted verdict's version, zero for any refusal.
	version [3]int
}

var checks = struct {
	sync.Mutex
	paths map[string][]*cachedCheck
}{paths: make(map[string][]*cachedCheck)}

func sameIdentity(a, b os.FileInfo) bool {
	// SameFile compares device/inode on Unix and the native file identity elsewhere.
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Check probes the supplied absolute executable under the operation's cwd and
// environment. Nil env inherits. Completed binary verdicts are cached per
// path + device/inode/size/mtime; unavailable Git and interruptions are not cached.
// Concurrent checks share a probe when their effective subprocess bounds match.
// Unavailable Git returns nil so the caller
// retains its operational lookup/start-failure handling; nil is not always an
// acceptance. Only completed binary verdicts are cached; timeouts, signals,
// cancellation and incomplete capture remain transient.
func Check(ctx context.Context, path, dir string, env []string) error {
	return CheckWithTimeout(ctx, path, dir, env, defaultProbeTimeout)
}

const defaultProbeTimeout = 5 * time.Second

// CheckWithTimeout is Check with a caller-supplied probe subprocess bound, capped
// at five seconds. A non-positive bound starts no subprocess; without a cached
// verdict it refuses without caching the failure.
// Caller cancellation remains cancellation; expiry of the probe bound is a typed
// version_probe_failed refusal. Cached verdicts retain the same identity policy.
func CheckWithTimeout(ctx context.Context, path, dir string, env []string, timeout time.Duration) error {
	_, err := checked(ctx, path, dir, env, timeout)
	return err
}

// Supports answers a feature question from the same probe and cache as Check.
// A refused Git returns its refusal; an unavailable Git supports nothing.
func Supports(ctx context.Context, path, dir string, env []string, minimum string) (bool, error) {
	version, err := checked(ctx, path, dir, env, defaultProbeTimeout)
	if err != nil {
		return false, err
	}
	return atLeast(version, minimum), nil
}

func atLeast(version [3]int, minimum string) bool {
	floor, ok := ParseVersion("git version " + minimum + "\n")
	if !ok {
		return false
	}
	for i, part := range version {
		if part != floor[i] {
			return part > floor[i]
		}
	}
	return true
}

// checked owns the single probe/cache path. Every unaccepted verdict has a zero
// version; publication retains the same copied, rootless diagnostic as Check.
func checked(ctx context.Context, path, dir string, env []string, timeout time.Duration) ([3]int, error) {
	var none [3]int
	if err := ctx.Err(); err != nil {
		return none, err
	}
	if !filepath.IsAbs(path) {
		return none, errors.New("git check requires an absolute executable")
	}
	info, err := os.Stat(path)
	if err != nil {
		return none, ctx.Err() // nil while live: the operational call owns unavailable Git
	}
	// Test executability of this exact absolute path, without searching PATH or
	// selecting another binary. Permission loss must take precedence over an
	// earlier cached verdict; executable mode is not part of the identity key.
	if _, err := exec.LookPath(path); err != nil {
		return none, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	timeout = min(timeout, defaultProbeTimeout)
	checks.Lock()
	var inFlight *cachedCheck
	for _, entry := range checks.paths[path] {
		if !sameIdentity(entry.info, info) {
			continue
		}
		if entry.cached {
			checks.Unlock()
			if err := ctx.Err(); err != nil {
				return none, err
			}
			return entry.version, copyProbeDiagnostic(ctx, entry.err)
		}
		if timeout > 0 && timeout == entry.bound {
			inFlight = entry
		}
	}
	if timeout <= 0 {
		checks.Unlock()
		return none, refusal("version_probe_failed", "unknown")
	}
	if inFlight != nil {
		checks.Unlock()
		select {
		case <-ctx.Done():
			return none, ctx.Err()
		case <-inFlight.done:
			if err := ctx.Err(); err != nil {
				return none, err
			}
			// An interrupted probe is uncached and belongs to its initiating
			// caller's context. A live waiter must obtain its own observation.
			if errors.Is(inFlight.err, context.Canceled) || errors.Is(inFlight.err, context.DeadlineExceeded) {
				return checked(ctx, path, dir, env, timeout)
			}
			return inFlight.version, copyProbeDiagnostic(ctx, inFlight.err)
		}
	}
	entry := &cachedCheck{info: info, bound: timeout, done: make(chan struct{})}
	checks.paths[path] = append(checks.paths[path], entry)
	checks.Unlock()
	version, cacheable, err := probe(ctx, path, dir, env, timeout)
	after, statErr := os.Stat(path)
	stable := statErr == nil && sameIdentity(info, after)
	if statErr != nil {
		// A vanished/inaccessible selected path is still the operation's error.
		err = nil
	} else if !stable && cacheable && err == nil {
		err = refusal("version_probe_failed", "unknown")
	}
	if interrupted := ctx.Err(); interrupted != nil {
		if !errors.Is(err, interrupted) {
			err = interrupted
		}
		cacheable = false
	}
	checks.Lock()
	entry.err = err
	if err != nil || !stable || !cacheable {
		version = none
	}
	entry.version = version
	entry.cached = stable && cacheable
	if entry.cached {
		// Separate bounds may have probed in parallel. Retain the first stable
		// verdict while delivering this probe's own result to its waiters.
		for _, candidate := range checks.paths[path] {
			if candidate != entry && candidate.cached && sameIdentity(candidate.info, info) {
				entry.cached = false
				break
			}
		}
	}
	if !entry.cached {
		entries := checks.paths[path]
		for i, candidate := range entries {
			if candidate == entry {
				checks.paths[path] = append(entries[:i], entries[i+1:]...)
				break
			}
		}
		if len(checks.paths[path]) == 0 {
			delete(checks.paths, path)
		}
	}
	close(entry.done)
	checks.Unlock()
	return version, copyProbeDiagnostic(ctx, err)
}

// runVersionProbe lets same-package tests inject a subprocess timer at the Spec.
var runVersionProbe = execproc.Run

// probe reports whether its outcome is a completed verdict about the binary.
// StartError is unavailable (no verdict). Timeout, Cancelled, signalled ExitError
// (negative exit code), and Success with a capture/wait error are transient.
// Only normal completion (including a non-zero exit) can populate the cache.
func probe(ctx context.Context, path, dir string, env []string, timeout time.Duration) (version [3]int, cacheable bool, outcome error) {
	var none [3]int
	result := runVersionProbe(execproc.WithoutValues(ctx), execproc.Spec{Binary: path, Args: []string{"--version"}, Dir: dir, Env: env, ReplaceEnv: env != nil, Timeout: timeout, WaitDelay: 100 * time.Millisecond, MaxCaptureBytes: 256})
	defer func() { outcome = probeDiagnostic(ctx, result, outcome) }()
	if err := ctx.Err(); err != nil {
		return none, false, err
	}
	switch result.Class {
	case execproc.StartError:
		return none, false, nil
	case execproc.ExitError:
		// A signal/kill has no normal exit status. It says nothing about the
		// executable's ability to report a version on the next attempt.
		return none, result.ExitCode > 0, refusal("version_probe_failed", "unknown")
	case execproc.Success:
		// execproc can classify a pipe WaitDelay expiry as Success with Err set.
		// Incomplete capture is transient even if stdout contains a valid version.
		if result.Err != nil {
			return none, false, refusal("version_probe_failed", "unknown")
		}
	default: // Timeout, Cancelled, or an unrecognized future class.
		return none, false, refusal("version_probe_failed", "unknown")
	}
	version, ok := ParseVersion(result.Stdout)
	if !ok || result.StdoutTruncated {
		return none, true, refusal("unparseable_version", "unknown")
	}
	minimum, _ := ParseVersion("git version " + MinimumVersion + "\n")
	for i, part := range version {
		if part < minimum[i] {
			return none, true, refusal("too_old", fmt.Sprintf("%d.%d.%d", version[0], version[1], version[2]))
		}
		if part > minimum[i] {
			break
		}
	}
	return version, true, nil
}
