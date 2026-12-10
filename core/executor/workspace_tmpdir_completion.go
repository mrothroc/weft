package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/gitcompat"
)

const (
	tmpdirCheckoutName  = "checkout"
	tmpdirOriginMarker  = ".weft-tmpdir-v1"
	tmpdirInspectBudget = 30 * time.Second
)

// ErrTmpdirWorkspaceResultUncovered identifies changes in a disposable workspace
// that cannot be delivered on completion.
var ErrTmpdirWorkspaceResultUncovered = errors.New("tmpdir workspace contains uncovered changes")

type tmpdirAllocation struct {
	parent, root, id         string
	parentInfo, checkoutInfo os.FileInfo
	lease                    LeaseRef
	cloned                   bool
	baselineGit              [sha256.Size]byte
	baselineTree             map[string][sha256.Size]byte
	storedArtifacts          map[string]string
	storedArtifactDirs       map[string]struct{}
	completionChecked        bool
	completionErr            error
}

// IsBuiltinTmpdirAllocation recognizes the allocation even through provisioner wrappers.
func (ws *Workspace) IsBuiltinTmpdirAllocation() bool { return ws != nil && ws.tmpdir != nil }

// RecordStoredArtifacts records the files and created directories of a
// store-acknowledged publish on this built-in tmpdir allocation.
func (ws *Workspace) RecordStoredArtifacts(files []ArtifactFile, createdDirs []string) {
	if !ws.IsBuiltinTmpdirAllocation() {
		return
	}
	a := ws.tmpdir
	if a.storedArtifacts == nil {
		a.storedArtifacts = make(map[string]string)
		a.storedArtifactDirs = make(map[string]struct{})
	}
	for _, file := range files {
		a.storedArtifacts[file.Path] = file.Digest
	}
	for _, dir := range createdDirs {
		a.storedArtifactDirs[dir] = struct{}{}
	}
}

func attachTmpdirAllocation(ctx context.Context, ws *Workspace, opts ProvisionOpts) error {
	parent := ws.RootDir
	parentInfo, err := os.Lstat(parent)
	if err != nil {
		return err
	}
	a := &tmpdirAllocation{
		parent: parent, root: filepath.Join(parent, tmpdirCheckoutName), id: ws.ID,
		parentInfo: parentInfo, lease: opts.Lease, cloned: opts.RepoURL != "",
	}
	ws.RootDir, ws.tmpdir = a.root, a
	if err := os.Mkdir(a.root, 0700); err != nil {
		return err
	}
	if a.cloned {
		if err := cloneRepo(ctx, a.root, opts.RepoURL, opts.Branch); err != nil {
			return fmt.Errorf("clone repo: %w", err)
		}
	}
	if a.checkoutInfo, err = os.Lstat(a.root); err != nil {
		return err
	}
	// The marker is outside the checkout and serves only to deny gate-only
	// completion after restart. It contains no lease information or baseline.
	if err := os.WriteFile(filepath.Join(parent, tmpdirOriginMarker), nil, 0600); err != nil {
		return err
	}
	if a.cloned {
		a.baselineTree = make(map[string][sha256.Size]byte)
		if a.baselineGit, err = a.snapshot(ctx, true); err != nil {
			return fmt.Errorf("record tmpdir workspace baseline: %w", err)
		}
	}
	return nil
}

func captureTmpdirCompletion(ctx context.Context, ws *Workspace, lease LeaseRef, result *RunResult) error {
	a := ws.tmpdir
	a.completionChecked = true
	if lease != a.lease || ws.RootDir != a.root || ws.ID != a.id {
		a.completionErr = errors.New("tmpdir workspace acquisition changed")
	} else {
		a.completionErr = a.checkBaseline(ctx)
	}
	if a.completionErr != nil {
		return &WorkspaceResultRecoveryError{RootDir: a.root, Allocation: a.parent, Err: a.completionErr}
	}
	if result.Completion == nil {
		result.Completion = &CompletionSummary{}
	}
	result.WorkspaceResultRef = nil
	result.Completion.ResultAbsenceReason = NoWorkspaceResult
	return nil
}

func tmpdirCleanupRoot(ctx context.Context, ws *Workspace) (string, error) {
	a := ws.tmpdir
	if a == nil {
		return ws.RootDir, nil
	}
	if ws.RootDir != a.root || ws.ID != a.id {
		return "", errors.New("tmpdir workspace identity changed before cleanup")
	}
	info, err := os.Lstat(a.parent)
	if errors.Is(err, os.ErrNotExist) {
		return a.parent, nil
	}
	if err != nil {
		return "", err
	}
	if !os.SameFile(a.parentInfo, info) {
		return "", errors.New("tmpdir allocation directory changed before cleanup")
	}
	if a.completionChecked {
		if a.completionErr != nil {
			return "", &WorkspaceResultRecoveryError{RootDir: a.root, Err: a.completionErr}
		}
		if err := a.checkBaseline(ctx); err != nil {
			return "", &WorkspaceResultRecoveryError{RootDir: a.root, Err: err}
		}
	}
	return a.parent, nil
}

// CheckTmpdirCheckpointRecovery refuses gate-only replay of built-in tmpdir
// allocations. The configured provider also covers checkpoints predating the marker.
func CheckTmpdirCheckpointRecovery(p Provisioner, root string) error {
	_, builtin := p.(*tmpdirProvisioner)
	if !builtin {
		parent := filepath.Dir(root)
		if !filepath.IsAbs(root) || filepath.Base(root) != tmpdirCheckoutName || !strings.HasPrefix(filepath.Base(parent), tmpdirAllocationPrefix) {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(parent, tmpdirOriginMarker)); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	return &WorkspaceResultRecoveryError{RootDir: root, Err: errors.New("tmpdir checkpoint has no live completion baseline")}
}

func (a *tmpdirAllocation) checkBaseline(ctx context.Context) error {
	observed, err := a.snapshot(ctx, false)
	if err == nil && observed != a.baselineGit {
		err = ErrTmpdirWorkspaceResultUncovered
	}
	return err
}

func (a *tmpdirAllocation) checkLocation() error {
	for _, dir := range []struct {
		path string
		info os.FileInfo
	}{{a.parent, a.parentInfo}, {a.root, a.checkoutInfo}} {
		current, err := os.Lstat(dir.path)
		if err != nil {
			return err
		}
		if !current.IsDir() || !os.SameFile(dir.info, current) {
			return errors.New("tmpdir workspace directory changed")
		}
	}
	entries, err := os.ReadDir(a.parent)
	if err != nil {
		return err
	}
	if len(entries) != 2 || entries[0].Name() != tmpdirOriginMarker || entries[1].Name() != tmpdirCheckoutName {
		return ErrTmpdirWorkspaceResultUncovered
	}
	marker, err := entries[0].Info()
	if err == nil && (!marker.Mode().IsRegular() || marker.Size() != 0) {
		return ErrTmpdirWorkspaceResultUncovered
	}
	return err
}

// snapshot checks the working tree and observes Git metadata independently of
// any stored artifact coverage. At provisioning it records the clone's tree.
func (a *tmpdirAllocation) snapshot(ctx context.Context, recordBaseline bool) ([sha256.Size]byte, error) {
	var result [sha256.Size]byte
	ctx, cancel := context.WithTimeout(ctx, tmpdirInspectBudget)
	defer cancel()
	if err := a.checkLocation(); err != nil {
		return result, err
	}
	root, err := os.OpenRoot(a.root)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }() // read-only handle; nothing to flush
	if err := a.checkCheckout(ctx, root, recordBaseline); err != nil {
		return result, err
	}
	if a.cloned {
		result, err = a.snapshotGit(ctx, root)
		if err != nil {
			return result, err
		}
	}
	if err := a.checkLocation(); err != nil {
		return result, err
	}
	return result, ctx.Err()
}

// Keep a digest per baseline entry so a covered file can be excluded even
// when that path was already present in the original clone. Missing baseline
// entries remain changes, and recorded directories never suppress descendants.
func (a *tmpdirAllocation) checkCheckout(ctx context.Context, root *os.Root, recordBaseline bool) error {
	seen := 0
	err := walkTmpdirTree(ctx, root, ".", func(path string, entry fs.DirEntry) error {
		if a.cloned && path == ".git" {
			return fs.SkipDir
		}
		if !a.cloned && path == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if recordBaseline {
			var digest [sha256.Size]byte
			digest, err = tmpdirEntryDigest(ctx, root, path, info)
			if err == nil {
				a.baselineTree[path] = digest
			}
			return err
		}
		baseline, existed := a.baselineTree[path]
		if existed {
			seen++
		}
		covered, err := a.artifactCovered(ctx, root, path, info)
		if err != nil || covered {
			return err
		}
		if !existed {
			return ErrTmpdirWorkspaceResultUncovered
		}
		current, err := tmpdirEntryDigest(ctx, root, path, info)
		if err == nil && current != baseline {
			return ErrTmpdirWorkspaceResultUncovered
		}
		return err
	})
	if err == nil && !recordBaseline && seen != len(a.baselineTree) {
		return ErrTmpdirWorkspaceResultUncovered
	}
	return err
}

func (a *tmpdirAllocation) artifactCovered(ctx context.Context, root *os.Root, path string, info os.FileInfo) (bool, error) {
	if digest, stored := a.storedArtifacts[path]; stored {
		if !info.Mode().IsRegular() || info.Size() > MaxArtifactBytes {
			return false, ErrTmpdirWorkspaceResultUncovered
		}
		current := sha256.New()
		if err := copyTmpdirFile(ctx, root, path, info, current); err != nil {
			return false, err
		}
		if hex.EncodeToString(current.Sum(nil)) != digest {
			return false, ErrTmpdirWorkspaceResultUncovered
		}
		return true, nil
	}
	_, created := a.storedArtifactDirs[path]
	return info.IsDir() && created, nil
}

// The logical index, commit, refs and reflogs cover work outside the visible
// tree, including staged-only changes and commits later reset away.
func (a *tmpdirAllocation) snapshotGit(ctx context.Context, root *os.Root) ([sha256.Size]byte, error) {
	var result [sha256.Size]byte
	gitDir, err := root.Lstat(".git")
	if err != nil || !gitDir.IsDir() {
		return result, errors.New("tmpdir clone Git directory is unavailable")
	}
	state := sha256.New()
	for _, args := range [][]string{
		{"rev-parse", "--verify", "HEAD^{commit}"},
		{"for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)"},
		{"ls-files", "--stage", "-v", "-z"},
	} {
		observation := sha256.New()
		cmd := discardGitCommand(ctx, a.root, args...)
		gitPath := filepath.Join(a.root, ".git")
		cmd.Env = append(cmd.Env, "GIT_DIR="+gitPath, "GIT_COMMON_DIR="+gitPath, "GIT_WORK_TREE="+a.root, "GIT_ALLOW_PROTOCOL=")
		if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
			return result, err
		}
		cmd.Stdout = observation
		if err := cmd.Run(); err != nil {
			return result, fmt.Errorf("inspect tmpdir Git %s: %w", args[0], err)
		}
		state.Write(observation.Sum(nil))
	}
	hashEntry := func(path string, entry fs.DirEntry) error {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return hashTmpdirEntry(ctx, root, path, info, state)
	}
	if err := walkTmpdirTree(ctx, root, ".git/HEAD", hashEntry); err != nil {
		return result, err
	}
	if logs, err := root.Lstat(".git/logs"); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return result, err
		}
		if !logs.IsDir() {
			return result, ErrTmpdirWorkspaceResultUncovered
		}
		if err := walkTmpdirTree(ctx, root, ".git/logs", hashEntry); err != nil {
			return result, err
		}
	}
	copy(result[:], state.Sum(nil))
	return result, nil
}

func walkTmpdirTree(ctx context.Context, root *os.Root, start string, visit func(string, fs.DirEntry) error) error {
	return fs.WalkDir(root.FS(), start, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return visit(path, entry)
	})
}

func tmpdirEntryDigest(ctx context.Context, root *os.Root, path string, info os.FileInfo) ([sha256.Size]byte, error) {
	var result [sha256.Size]byte
	state := sha256.New()
	err := hashTmpdirEntry(ctx, root, path, info, state)
	copy(result[:], state.Sum(nil))
	return result, err
}

func hashTmpdirEntry(ctx context.Context, root *os.Root, path string, info os.FileInfo, state io.Writer) error {
	_, _ = fmt.Fprintf(state, "%q %d\n", path, info.Mode()) // hash writes cannot fail
	switch {
	case info.IsDir():
		return nil
	case info.Mode()&os.ModeSymlink != 0:
		target, err := root.Readlink(path)
		_, _ = fmt.Fprintf(state, "%q\n", target)
		return err
	case info.Mode().IsRegular():
		_, _ = fmt.Fprintf(state, "%d\n", info.Size())
		return copyTmpdirFile(ctx, root, path, info, state)
	default:
		return ErrTmpdirWorkspaceResultUncovered
	}
}

func copyTmpdirFile(ctx context.Context, root *os.Root, path string, expected os.FileInfo, dest io.Writer) error {
	file, err := root.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }() // read-only handle; nothing to flush
	before, err := file.Stat()
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() || !os.SameFile(expected, before) || before.Size() != expected.Size() || before.Mode() != expected.Mode() || !before.ModTime().Equal(expected.ModTime()) {
		return ErrTmpdirWorkspaceResultUncovered
	}
	n, err := io.Copy(dest, io.LimitReader(tmpdirContextReader{ctx: ctx, Reader: file}, before.Size()+1))
	if err != nil {
		return err
	}
	after, err := root.Lstat(path)
	if err == nil && (n != before.Size() || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime())) {
		return ErrTmpdirWorkspaceResultUncovered
	}
	return err
}

type tmpdirContextReader struct {
	ctx context.Context
	io.Reader
}

func (r tmpdirContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
