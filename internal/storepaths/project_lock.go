package storepaths

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"wefthq.dev/weft/internal/pathutil"
)

const projectStoreLock = "project-store.lock"
const projectStoreLockWait = 2 * time.Second
const PendingProjectArchive = ".legacy-archive-pending.json"

var ErrProjectStoreBusy = errors.New("project store lock is busy")
var ErrProjectStoreLockTimeout = errors.New("timed out waiting for project store lock")
var ErrProjectArchivePending = errors.New("legacy archive recovery required")

// ErrProjectStoreLockIO identifies a filesystem failure during lock admission.
var ErrProjectStoreLockIO = errors.New("project store lock I/O failed")

// ProjectFamilyDir resolves direct paths and aliases of either project family.
func ProjectFamilyDir(path string) (string, error) {
	if path == "" || path == ":memory:" {
		return "", nil
	}
	if dir := projectFamilyPathDir(path); dir != "" {
		parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
		if err != nil {
			return "", err
		}
		absolute, err := filepath.Abs(parent)
		return filepath.Join(absolute, DirName), err
	}
	resolved, err := NormalizeStorePath(path)
	if err != nil {
		return "", err
	}
	return projectFamilyPathDir(resolved), nil
}

func projectFamilyPathDir(path string) string {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	if filepath.Base(dir) == DirName && (base == ProjectDBFileName || base == LegacyProjectDBFileName) {
		return dir
	}
	return ""
}

// LockProjectStore anchors the state directory. Shared admission has a bounded
// wait. Exclusive maintenance admission fails immediately on contention.
// A nil guard denotes an absent directory, or a path outside the project family.
func LockProjectStore(dir string, create, exclusive bool) (*ProjectStoreGuard, error) {
	return openProjectStoreGuard(context.Background(), dir, create, true, exclusive)
}

// ProbeProjectStore keeps the same exclusion as a store opener without
// creating project state or materializing the permanent lock.
func ProbeProjectStore(dir string, exclusive bool) (*ProjectStoreGuard, error) {
	return ProbeProjectStoreContext(context.Background(), dir, exclusive)
}

// ProbeProjectStoreContext bounds the probe's shared lock wait by ctx.
func ProbeProjectStoreContext(ctx context.Context, dir string, exclusive bool) (*ProjectStoreGuard, error) {
	return openProjectStoreGuard(ctx, dir, false, false, exclusive)
}

func openProjectStoreGuard(ctx context.Context, dir string, createDir, createLock, exclusive bool) (*ProjectStoreGuard, error) {
	if dir == "" {
		return nil, nil
	}
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	leaf := filepath.Base(dir)
	info, err := parent.Lstat(leaf)
	if errors.Is(err, os.ErrNotExist) {
		if !createDir {
			return nil, nil
		}
		if err := parent.Mkdir(leaf, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		info, err = parent.Lstat(leaf)
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("invalid project state directory %q", dir)
	}
	if !info.IsDir() {
		return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.ENOTDIR}
	}
	root, err := parent.OpenRoot(leaf)
	if err != nil {
		return nil, err
	}
	g := &ProjectStoreGuard{Root: root, dir: dir, identity: info, exclusive: exclusive}
	if !exclusive {
		g.deadline = time.Now().Add(projectStoreLockWait)
	}
	if err := g.acquire(ctx, createLock); err != nil {
		_ = g.Close()
		return nil, g.admissionError(err)
	}
	return g, nil
}

type ProjectStoreGuard struct {
	Root      *os.Root
	directory *os.File
	file      *os.File
	dir       string
	identity  os.FileInfo
	exclusive bool
	deadline  time.Time
}

func (g *ProjectStoreGuard) admissionError(err error) error {
	if errors.Is(err, ErrProjectStoreLockTimeout) {
		return fmt.Errorf("%w %q after %s", err, filepath.Join(g.dir, projectStoreLock), projectStoreLockWait)
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return fmt.Errorf("%w: %w", ErrProjectStoreLockIO, err)
	}
	return err
}

func (g *ProjectStoreGuard) acquire(ctx context.Context, create bool) error {
	// Maintenance must also exclude readers that guarded the directory before
	// the permanent inode appeared.
	if g.exclusive {
		return g.acquireFirst(ctx, create)
	}
	prior, err := g.Root.Lstat(projectStoreLock)
	if errors.Is(err, os.ErrNotExist) {
		return g.acquireFirst(ctx, create)
	}
	if err != nil {
		return err
	}
	return g.acquireExisting(ctx, prior)
}

func (g *ProjectStoreGuard) acquireExisting(ctx context.Context, info os.FileInfo) error {
	if err := validateProjectLock(info); err != nil {
		return err
	}
	file, err := g.Root.Open(projectStoreLock)
	if err != nil {
		return err
	}
	return g.lockAndVerify(ctx, file, info)
}

func (g *ProjectStoreGuard) acquireFirst(ctx context.Context, create bool) error {
	var err error
	g.directory, err = g.Root.Open(".")
	if err != nil {
		return err
	}
	if err := lockProjectDescriptor(ctx, g.directory, g.exclusive, g.deadline); err != nil {
		return err
	}
	prior, err := g.Root.Lstat(projectStoreLock)
	if err == nil {
		return g.acquireExisting(ctx, prior)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !create {
		return g.verify(ctx)
	}
	file, err := pathutil.OpenOrCreateRootFile(g.Root, projectStoreLock, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	return g.lockAndVerify(ctx, file, nil)
}

func (g *ProjectStoreGuard) lockAndVerify(ctx context.Context, file *os.File, prior os.FileInfo) (err error) {
	defer func() {
		if err != nil {
			_ = file.Close()
		}
	}()
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if err := validateProjectLock(opened); err != nil {
		return err
	}
	if prior != nil && !os.SameFile(prior, opened) {
		return errors.New("project store lock identity changed")
	}
	if err := lockProjectDescriptor(ctx, file, g.exclusive, g.deadline); err != nil {
		return err
	}
	if err := g.verifyDirectory(); err != nil {
		return err
	}
	leaf, err := g.Root.Lstat(projectStoreLock)
	if err != nil {
		return err
	}
	if err := verifyProjectLockIdentity(leaf, file); err != nil {
		return err
	}
	g.file = file
	return nil
}

func validateProjectLock(info os.FileInfo) error {
	if err := RequireRegularSingleLink(info); err != nil {
		return err
	}
	if info.Mode().Perm() != 0600 || !ownsProjectLock(info) {
		return errors.New("project store lock must be owned by the current user with mode 0600")
	}
	return nil
}

func (g *ProjectStoreGuard) Verify() error {
	return g.VerifyContext(context.Background())
}

// VerifyContext checks the guard and bounds any wait to adopt a new lock inode.
func (g *ProjectStoreGuard) VerifyContext(ctx context.Context) error {
	if g.file == nil {
		return g.admissionError(g.verify(ctx))
	}
	return g.verify(ctx)
}

func (g *ProjectStoreGuard) verifyDirectory() error {
	dir, err := os.Lstat(g.dir)
	if err != nil || !dir.IsDir() || !os.SameFile(g.identity, dir) {
		return errors.Join(err, errors.New("project state directory changed"))
	}
	anchored, err := g.Root.Stat(".")
	if err != nil || !os.SameFile(dir, anchored) {
		return errors.Join(err, errors.New("project state directory anchor changed"))
	}
	return nil
}

func (g *ProjectStoreGuard) verify(ctx context.Context) error {
	if err := g.verifyDirectory(); err != nil {
		return err
	}
	leaf, err := g.Root.Lstat(projectStoreLock)
	if g.file == nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if g.exclusive {
			return errors.Join(err, errors.New("project store lock appeared during directory admission"))
		}
		if err != nil {
			return err
		}
		// Keep the directory guard while adopting the first permanent inode.
		return g.acquireExisting(ctx, leaf)
	}
	if err != nil {
		return err
	}
	return verifyProjectLockIdentity(leaf, g.file)
}

func verifyProjectLockIdentity(leaf os.FileInfo, file *os.File) error {
	if err := validateProjectLock(leaf); err != nil {
		return err
	}
	handle, err := file.Stat()
	if err != nil || !os.SameFile(leaf, handle) {
		return errors.Join(err, errors.New("project store lock identity changed"))
	}
	return nil
}

func (g *ProjectStoreGuard) CheckPending() error {
	if g == nil {
		return nil
	}
	_, err := g.Root.Lstat(PendingProjectArchive)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: see %q and docs/migrate-and-escape.md", ErrProjectArchivePending, filepath.Join(g.dir, PendingProjectArchive))
}

func (g *ProjectStoreGuard) Close() error {
	if g == nil {
		return nil
	}
	err := g.Root.Close()
	if g.file != nil {
		err = errors.Join(err, g.file.Close())
	}
	if g.directory != nil {
		err = errors.Join(err, g.directory.Close())
	}
	return err
}
