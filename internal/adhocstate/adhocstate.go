// Package adhocstate resolves where an ad hoc dispatch keeps its run state.
//
// A source directory that is an initialized weft project keeps its own store. A
// linked Git worktree of such a project uses the project's store, so run state
// and the retained lease branch land in the same repository. Any other source
// keeps no state at all: run state (daemon.db, enrollment locks, run-sessions)
// is keyed by the canonical source path under the effective runtime root's
// adhoc-states directory, leaving the source byte-identical.
//
// Resolve is pure. Ensure creates the keyed runtime directory and writes its
// source marker atomically, fsynced and renamed into place, so a concurrent
// reader never sees a partial marker. A marker that names another source is a
// SourceMismatchError; an empty or truncated crash artifact is a
// SourceMarkerError naming the marker path.
package adhocstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// SourceMarkerName records the canonical source path inside a keyed state root.
const SourceMarkerName = "source"

// SourceMismatchError reports a keyed state root whose marker names a different
// canonical source. It is never silently reused.
type SourceMismatchError struct {
	StoreRoot, Recorded, Requested string
}

func (e *SourceMismatchError) Error() string {
	return fmt.Sprintf("ad hoc state root %q belongs to source %q, not %q", e.StoreRoot, e.Recorded, e.Requested)
}

// SourceMarkerError reports a marker that cannot name any source: it is empty
// or a truncated prefix of the requested source, as a crash before the atomic
// write could leave. It names the marker path so an operator can remove it, and
// is deliberately distinct from a complete but different source.
type SourceMarkerError struct {
	StoreRoot, Path, Recorded string
}

func (e *SourceMarkerError) Error() string {
	return fmt.Sprintf("ad hoc state root %q has an incomplete source marker %q (%q); remove it to reinitialize", e.StoreRoot, e.Path, e.Recorded)
}

// Resolved names the source directory and the directory that owns its run state.
type Resolved struct {
	// SourceRoot is the canonical physical source (the git/engine root).
	SourceRoot string
	// StoreRoot is where the source's .weft run state lives.
	StoreRoot string
	// Runtime is true when StoreRoot is a keyed directory under the runtime root
	// rather than the source or its project checkout.
	Runtime bool
}

// Resolve maps sourceRoot to its run-state root without creating anything.
func Resolve(ctx context.Context, inputs runtimepath.Inputs, sourceRoot string) (Resolved, error) {
	if strings.TrimSpace(sourceRoot) == "" {
		return Resolved{}, errors.New("ad hoc source is empty")
	}
	physical, err := executor.CanonicalWorktreePath(sourceRoot)
	if err != nil {
		return Resolved{}, fmt.Errorf("canonicalize ad hoc source: %w", err)
	}
	source := filepath.FromSlash(physical)
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return Resolved{}, fmt.Errorf("ad hoc source must be a directory: %q", sourceRoot)
	}
	if storepaths.IsProjectRoot(source, inputs.Home) {
		return Resolved{SourceRoot: source, StoreRoot: source}, nil
	}
	if main, ok := projectWorktree(ctx, source, inputs.Home); ok {
		return Resolved{SourceRoot: source, StoreRoot: main}, nil
	}
	layout, err := inputs.Layout()
	if err != nil {
		return Resolved{}, err
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(source)))
	storeRoot := layout.AdhocStateRoot(hex.EncodeToString(sum[:]))
	if err := checkMarker(storeRoot, source); err != nil {
		return Resolved{}, err
	}
	return Resolved{SourceRoot: source, StoreRoot: storeRoot, Runtime: true}, nil
}

// Ensure resolves sourceRoot and, for a keyed runtime root, creates the 0700
// state directory and its source marker. A non-empty keyed root without a
// matching marker is refused, never adopted.
func Ensure(ctx context.Context, inputs runtimepath.Inputs, sourceRoot string) (Resolved, error) {
	resolved, err := Resolve(ctx, inputs, sourceRoot)
	if err != nil {
		return Resolved{}, err
	}
	if !resolved.Runtime {
		return resolved, nil
	}
	if err := runtimepath.EnsurePrivateDirectory(resolved.StoreRoot); err != nil {
		return Resolved{}, err
	}
	if err := ensureMarker(resolved.StoreRoot, resolved.SourceRoot); err != nil {
		return Resolved{}, err
	}
	return resolved, nil
}

// projectWorktree returns the main checkout of a linked worktree whose project
// store lives there. A bare repository and a non-project main checkout are
// excluded.
func projectWorktree(ctx context.Context, source, home string) (string, bool) {
	common, err := executor.WorktreeCommonDirectory(ctx, source)
	if err != nil {
		return "", false
	}
	if filepath.Base(common) != ".git" {
		return "", false // bare or non-standard repository layout
	}
	main := filepath.Dir(common)
	if !storepaths.IsProjectRoot(main, home) {
		return "", false
	}
	physical, err := executor.CanonicalWorktreePath(main)
	if err != nil {
		return "", false
	}
	return filepath.FromSlash(physical), true
}

func checkMarker(storeRoot, source string) error {
	info, err := os.Lstat(storeRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("ad hoc state root is not a directory: %q", storeRoot)
	}
	entries, err := os.ReadDir(storeRoot)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}
	markerPath := filepath.Join(storeRoot, SourceMarkerName)
	raw, err := os.ReadFile(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("ad hoc state root %q has no source marker; refusing to adopt it", storeRoot)
	}
	if err != nil {
		return err
	}
	return matchMarker(storeRoot, markerPath, source, strings.TrimSpace(string(raw)))
}

// matchMarker classifies an existing marker value. Empty or truncated values are
// crash artifacts; a complete different path is a mismatch against another
// source.
func matchMarker(storeRoot, markerPath, source, recorded string) error {
	if recorded == source {
		return nil
	}
	if recorded == "" || strings.HasPrefix(source, recorded) {
		return &SourceMarkerError{StoreRoot: storeRoot, Path: markerPath, Recorded: recorded}
	}
	return &SourceMismatchError{StoreRoot: storeRoot, Recorded: recorded, Requested: source}
}

// ensureMarker writes the source marker atomically. An existing matching marker
// is never rewritten; an existing incomplete or different marker is refused.
// The temporary file is created O_EXCL in the store root and fsynced before the
// rename, so a concurrent reader never sees a zero-byte marker.
func ensureMarker(storeRoot, source string) error {
	markerPath := filepath.Join(storeRoot, SourceMarkerName)
	raw, err := os.ReadFile(markerPath)
	if err == nil {
		return matchMarker(storeRoot, markerPath, source, strings.TrimSpace(string(raw)))
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(storeRoot, "."+SourceMarkerName+"-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.WriteString(source + "\n"); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, markerPath)
}
