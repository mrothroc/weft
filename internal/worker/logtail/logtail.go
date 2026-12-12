// Package logtail resolves and tails a headless worker's captured log sink.
//
// It is the single reuse seam shared by the `weft worker logs` CLI
// (internal/cli/worker_logs.go) and the MCP `worker` tool's observe-only `logs`
// action (internal/mcp). Both surfaces read the same sink file
// (~/.weft/runtime/workers/<id>.log), so the path-resolution and tailing logic
// lives here once rather than being duplicated per surface. The sink is redacted
// at write time by internal/worker/logsink, so the tail returned here is already
// safe to print; crash files are also sanitized before persistence. Capture-owned generation
// evidence gates every selected file; legacy access is explicit and read-only.
package logtail

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// ErrInvalidWorkerID is the named refusal for a worker id that is not a safe
// registry/log entry name (contains a path separator, or is "."/".."/a
// leading-dot name). It wraps runtimeregistry's rule so there is one grammar.
var ErrInvalidWorkerID = errors.New("logtail: invalid worker id")

// ErrUnsafeLogPath is the named refusal for a runtime-registry entry whose
// recorded LogPath is not the conventional <baseDir>/<id>.log sink path.
var ErrUnsafeLogPath = errors.New("logtail: refusing registry log path outside the worker log directory")

// validateWorkerID is the single up-front grammar check, delegating to the
// registry's exported rule rather than duplicating it.
func validateWorkerID(workerID string) error {
	if err := runtimeregistry.ValidateWorkerID(workerID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidWorkerID, err)
	}
	return nil
}

// DefaultTailLines is the number of trailing log lines returned when a caller
// does not request an explicit count. Shared by the CLI and MCP surfaces so
// both default identically.
const DefaultTailLines = 200

// Tailer resolves and tails headless worker log sinks under one runtime-registry
// base directory. Construct with NewWithInputs (an invocation-owned runtime pool)
// or NewAt (explicit base dir, used by tests to avoid touching the real ~/.weft).
type Tailer struct {
	reg     *runtimeregistry.Registry
	baseDir string
}

// newRuntimeRegistry opens the invocation-captured runtime registry for a
// tailer. Overridable so tests can observe the exact registry the tailer builds
// without touching the real ~/.weft.
var newRuntimeRegistry = func(inputs runtimepath.Inputs) (*runtimeregistry.Registry, error) {
	return runtimeregistry.NewWithInputs(inputs)
}

// NewWithInputs returns a Tailer rooted at the invocation-captured runtime
// pool's worker registry directory.
func NewWithInputs(inputs runtimepath.Inputs) (*Tailer, error) {
	reg, err := newRuntimeRegistry(inputs)
	if err != nil {
		return nil, err
	}
	return &Tailer{reg: reg, baseDir: reg.BaseDir()}, nil
}

// NewAt returns a Tailer rooted at an explicit runtime-registry base directory.
func NewAt(baseDir string) (*Tailer, error) {
	reg, err := runtimeregistry.NewAt(baseDir)
	if err != nil {
		return nil, err
	}
	return &Tailer{reg: reg, baseDir: baseDir}, nil
}

// RuntimeRoot identifies the selected pool without reconstructing its parent.
func (t *Tailer) RuntimeRoot() string { return t.reg.RuntimeRoot() }

// ResolveLogPath finds the sink file for workerID. It validates the id against
// the registry's entry-name grammar before any read, then prefers the runtime
// registry entry's recorded LogPath only when it is exactly the conventional
// <baseDir>/<id>.log sink path (after filepath.Clean). It falls back to the
// conventional path when no entry exists (e.g. the entry was reaped but the log
// lingers). A malformed or future-schema registry entry is a real error and is
// surfaced rather than masked by the fallback.
func (t *Tailer) ResolveLogPath(workerID string) (string, error) {
	if err := validateWorkerID(workerID); err != nil {
		return "", err
	}
	conventional := filepath.Join(t.baseDir, workerID+".log")
	entry, err := t.reg.Read(workerID)
	switch {
	case err == nil && entry.LogPath != "":
		if filepath.Clean(entry.LogPath) != filepath.Clean(conventional) {
			return "", fmt.Errorf("%w: worker %q records log path %q, want %q", ErrUnsafeLogPath, workerID, entry.LogPath, conventional)
		}
		return conventional, nil
	case err != nil && !os.IsNotExist(err):
		return "", err
	}
	return conventional, nil
}

// Tail resolves workerID's sink file and returns its last lines lines, followed
// by the worker's crash-dump section when it left one (see logsink.TailWithCrash).
// When lines <= 0 it uses DefaultTailLines, which bounds the log tail and the
// crash section independently. A missing sink surfaces as an os.IsNotExist error
// so callers can render an actionable "no log for worker" message. Tailing itself
// is delegated to logsink, including generation admission and rotation traversal;
// this package never reimplements the reader policy.
func (t *Tailer) Tail(workerID string, lines int) ([]byte, error) {
	if lines <= 0 {
		lines = DefaultTailLines
	}
	path, err := t.ResolveLogPath(workerID)
	if err != nil {
		return nil, err
	}
	result, err := logsink.ReadTail(path, lines, logsink.ReadOptions{})
	return result.Data, err
}

// Read shares generation admission and legacy policy across CLI and MCP.
func (t *Tailer) Read(workerID string, lines int, opt logsink.ReadOptions) (logsink.ReadResult, error) {
	if lines <= 0 {
		lines = DefaultTailLines
	}
	path, err := t.ResolveLogPath(workerID)
	if err != nil {
		return logsink.ReadResult{}, err
	}
	return logsink.ReadTail(path, lines, opt)
}
