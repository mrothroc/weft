//go:build unix

// Package enrollmentlock owns source-local enrollment exclusion. Provisioning
// precedes database genesis; acquisition never creates anything.
package enrollmentlock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/internal/pathutil"
)

var ErrIntegrity = errors.New("enrollment owner lock identity unavailable")

type files struct {
	root               *os.Root
	file               *os.File
	path               string
	journal, directory os.FileInfo
}

func openRoot(path string) (*files, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrIntegrity
	}
	parent := filepath.Dir(path)
	physical, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, err
	}
	path = filepath.Join(physical, filepath.Base(path))
	parent = physical
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	f := &files{root: root, path: path}
	f.directory, err = root.Stat(".")
	if err == nil {
		f.journal, err = root.Lstat(filepath.Base(path))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		} else if err == nil && !f.journal.Mode().IsRegular() {
			err = ErrIntegrity
		}
	}
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	return f, nil
}
func private(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int64(stat.Uid) == int64(os.Geteuid())
}
func (f *files) close() error {
	var e error
	if f.file != nil {
		e = f.file.Close()
	}
	return errors.Join(e, f.root.Close())
}
func (f *files) check() error {
	info, err := f.file.Stat()
	if err != nil {
		return err
	}
	if !private(info) {
		return ErrIntegrity
	}
	for _, name := range []string{Name(f.path), Name(f.path) + ".anchor"} {
		current, e := f.root.Lstat(name)
		if e != nil {
			return e
		}
		if !private(current) || !os.SameFile(info, current) {
			return ErrIntegrity
		}
	}
	parent, e := os.Stat(filepath.Dir(f.path))
	if e != nil {
		return e
	}
	if !os.SameFile(parent, f.directory) {
		return ErrIntegrity
	}

	return nil
}

// Provision prepares inert startup controls before ownership and any writer.
// It never replaces a member or acquires exclusion; the admitted owner syncs it.
func Provision(path string) (err error) {
	f, err := openRoot(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.close()) }()
	anchor, anchorErr := f.root.Lstat(Name(path) + ".anchor")
	leaf, leafErr := f.root.Lstat(Name(path))
	if errors.Is(leafErr, os.ErrNotExist) && anchorErr == nil {
		return ErrIntegrity
	}
	if leafErr != nil && !errors.Is(leafErr, os.ErrNotExist) {
		return leafErr
	}
	if anchorErr != nil && !errors.Is(anchorErr, os.ErrNotExist) {
		return anchorErr
	}
	if leafErr == nil && !private(leaf) {
		return ErrIntegrity
	}
	if anchorErr == nil && (!private(anchor) || !os.SameFile(leaf, anchor)) {
		return ErrIntegrity
	}
	f.file, err = pathutil.OpenOrCreateRootFile(f.root, Name(path), os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	info, err := f.file.Stat()
	if err != nil {
		return err
	}
	if !private(info) {
		return ErrIntegrity
	}
	if errors.Is(anchorErr, os.ErrNotExist) {
		if err = f.root.Link(Name(path), Name(path)+".anchor"); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if err = f.check(); err != nil {
		return err
	}
	return nil
}

// CheckExisting observes the existing pair; absent or replaced names fail closed.
func CheckExisting(path string) (err error) {
	f, err := openExisting(path)
	if err != nil {
		return err
	}
	return errors.Join(f.check(), f.close())
}
func openExisting(path string) (*files, error) {
	f, err := openRoot(path)
	if err != nil {
		return nil, err
	}
	f.file, err = f.root.OpenFile(Name(path), os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err == nil {
		err = f.check()
	}
	if err != nil {
		_ = f.close()
		return nil, err
	}
	return f, nil
}

type entry struct {
	files    *files
	ready    chan struct{}
	token    chan struct{}
	refs     int
	acquired bool
	err      error
}
type registry struct {
	sync.Mutex
	entries map[string]*entry
}

var owners = registry{entries: map[string]*entry{}}

// Lease is one exclusive, source-bound ownership lifetime. It lends no source
// write or recovery authority; CheckOwner must precede receipt publication.
type Lease struct {
	entry   *entry
	once    sync.Once
	journal os.FileInfo
}

func (l *Lease) CheckOwner() error {
	if err := l.entry.files.check(); err != nil {
		return err
	}
	if l.journal != nil {
		current, err := os.Lstat(l.entry.files.path)
		if err != nil {
			return err
		}
		if !current.Mode().IsRegular() || !os.SameFile(current, l.journal) {
			return ErrIntegrity
		}
	}
	return nil
}

// BindJournal adds the database identity only after native ownership.
func (l *Lease) BindJournal() error {
	if err := l.CheckOwner(); err != nil {
		return err
	}
	info, err := os.Lstat(l.entry.files.path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return ErrIntegrity
	}
	l.journal = info
	return nil
}

// Sync finalizes admitted incomplete startup while exclusion is held.
func (l *Lease) Sync() (err error) {
	if err = l.CheckOwner(); err != nil {
		return err
	}
	if err = l.entry.files.file.Sync(); err != nil {
		return err
	}
	directory, err := l.entry.files.root.Open(".")
	if err != nil {
		return err
	}
	err = errors.Join(directory.Sync(), directory.Close())
	if err != nil {
		return err
	}
	parent, err := os.Open(filepath.Dir(filepath.Dir(l.entry.files.path)))
	if err != nil {
		return err
	}
	return errors.Join(parent.Sync(), parent.Close())
}
func (l *Lease) Close() { l.once.Do(func() { l.entry.token <- struct{}{}; owners.drop(l.entry) }) }

func (r *registry) retire(e *entry) {
	if e.refs == 0 && e.acquired {
		delete(r.entries, e.files.path)
		_ = unix.Flock(int(e.files.file.Fd()), unix.LOCK_UN)
		_ = e.files.close()
	}
}
func (r *registry) drop(e *entry) { r.Lock(); defer r.Unlock(); e.refs--; r.retire(e) }

// Acquire bounds only the caller by ctx. A canceled caller leaves at most one
// native waiter per source/process, retained until acquisition and cleanup.
func Acquire(ctx context.Context, path string) (*Lease, error) { return acquire(ctx, path, nil) }
func acquire(ctx context.Context, path string, waiting func()) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := openExisting(path)
	if err != nil {
		return nil, err
	}
	path = f.path
	journal := f.journal
	owners.Lock()
	e := owners.entries[path]
	joined := e != nil
	if e == nil {
		e = &entry{files: f, ready: make(chan struct{}), token: make(chan struct{}, 1)}
		e.token <- struct{}{}
		owners.entries[path] = e
		go e.wait(waiting)
	} else {
		first, _ := e.files.file.Stat()
		next, _ := f.file.Stat()
		err = f.close()
		if err == nil && (first == nil || next == nil || !os.SameFile(first, next)) {
			err = ErrIntegrity
		}
		if err != nil {
			owners.Unlock()
			return nil, err
		}
	}
	e.refs++
	owners.Unlock()
	if joined && waiting != nil {
		waiting()
	}
	select {
	case <-ctx.Done():
		owners.drop(e)
		return nil, ctx.Err()
	case <-e.ready:
	}
	if e.err != nil {
		owners.drop(e)
		return nil, e.err
	}
	select {
	case <-ctx.Done():
		owners.drop(e)
		return nil, ctx.Err()
	case <-e.token:
	}
	l := &Lease{entry: e, journal: journal}
	if err = ctx.Err(); err == nil {
		err = l.CheckOwner()
	}
	if err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
func (e *entry) wait(waiting func()) {
	fd := int(e.files.file.Fd())
	err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		if waiting != nil {
			waiting()
		}
		// Wait in the kernel; callers withdraw through their contexts.
		err = unix.Flock(fd, unix.LOCK_EX)
	}
	if err == nil {
		err = e.files.check()
	}
	owners.Lock()
	defer owners.Unlock()
	e.err = err
	e.acquired = true
	close(e.ready)
	owners.retire(e)
}
