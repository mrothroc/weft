package storepaths

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

var ErrProtectedDestination = errors.New("protected output destination")

// OwnKindAllowance belongs to the native store owner. A nil file means a
// provably absent target; it is never permission to adopt an unknown file.
type OwnKindAllowance func(string, *os.File) error

// CheckedDestination pins an existing parent and the observed leaf. It does not
// write, truncate or publish anything. Callers retain their native effect owner.
type CheckedDestination struct {
	Root             *os.Root
	Name, Path       string
	parent           string
	parentInfo, info os.FileInfo
	protected        []os.FileInfo
	allowance        OwnKindAllowance
	fresh, created   bool
}

// RefuseProtectedDestination is a pure preflight, including for missing parents.
// The returned root is the longest existing resolved ancestor. Open relative to
// it without truncation, then VerifyFile before the first destructive operation.
func RefuseProtectedDestination(path string, protected []string, allowance OwnKindAllowance) (*CheckedDestination, error) {
	if path == "" {
		return nil, ErrProtectedDestination
	}
	resolved, err := NormalizeStorePath(path)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(resolved)
	for {
		_, e := os.Stat(parent)
		if e == nil {
			break
		}
		if !errors.Is(e, os.ErrNotExist) {
			return nil, e
		}
		next := filepath.Dir(parent)
		if next == parent {
			return nil, e
		}
		parent = next
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	c := &CheckedDestination{Root: root, Path: resolved, parent: parent, allowance: allowance}
	fail := func(e error) (*CheckedDestination, error) { return nil, errors.Join(e, root.Close()) }
	c.Name, err = filepath.Rel(parent, resolved)
	if err != nil {
		return fail(err)
	}
	c.parentInfo, err = root.Stat(".")
	if err != nil {
		return fail(err)
	}
	for _, p := range protected {
		i, e := os.Stat(p)
		if e == nil {
			c.protected = append(c.protected, i)
		} else if !errors.Is(e, os.ErrNotExist) {
			return fail(e)
		}
	}
	c.info, err = root.Lstat(c.Name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	c.fresh = errors.Is(err, os.ErrNotExist)
	if !c.fresh && !c.info.Mode().IsRegular() {
		return fail(ErrProtectedDestination)
	}
	database, reserved := protectedShape(resolved)
	if reserved {
		return fail(ErrProtectedDestination)
	}
	if c.fresh {
		if allowance != nil {
			if err = allowance(resolved, nil); err != nil {
				return fail(err)
			}
		} else if database {
			return fail(ErrProtectedDestination)
		}
		return c, nil
	}
	f, err := root.Open(c.Name)
	if err != nil {
		return fail(err)
	}
	if allowance != nil {
		err = allowance(resolved, f)
	} else if database {
		err = ErrProtectedDestination
	} else {
		err = c.checkFile(f)
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return fail(err)
	}
	if err = c.VerifyPath(); err != nil {
		return fail(err)
	}
	return c, nil
}
func (c *CheckedDestination) Fresh() bool { return c.fresh }

func (c *CheckedDestination) Close() error { return c.Root.Close() }
func (c *CheckedDestination) VerifyPath() error {
	parent, err := os.Stat(c.parent)
	if err != nil || !os.SameFile(parent, c.parentInfo) {
		return ErrProtectedDestination
	}
	info, err := c.Root.Lstat(c.Name)
	if c.fresh && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || c.info == nil || !os.SameFile(c.info, info) {
		return ErrProtectedDestination
	}
	f, e := c.Root.Open(c.Name)
	if e != nil {
		return e
	}
	if c.allowance != nil {
		if c.created && info.Size() == 0 {
			e = c.allowance(c.Path, nil)
		} else {
			e = c.allowance(c.Path, f)
		}
	} else {
		e = c.checkFile(f)
	}
	return errors.Join(e, f.Close())
}
func (c *CheckedDestination) VerifyFile(f *os.File) error {
	parent, err := os.Stat(c.parent)
	if err != nil || !os.SameFile(parent, c.parentInfo) {
		return ErrProtectedDestination
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ErrProtectedDestination
	}
	leaf, err := c.Root.Lstat(c.Name)
	if err != nil || !os.SameFile(info, leaf) {
		return ErrProtectedDestination
	}
	if c.info != nil && !os.SameFile(c.info, info) {
		return ErrProtectedDestination
	}
	for _, known := range c.protected {
		if os.SameFile(known, info) {
			return ErrProtectedDestination
		}
	}
	if !c.fresh {
		if c.allowance != nil {
			err = c.allowance(c.Path, f)
		} else {
			err = c.checkFile(f)
		}
		if err != nil {
			return err
		}
	}
	if c.fresh && info.Size() != 0 {
		return ErrProtectedDestination
	}
	c.info = info
	c.created = c.created || c.fresh
	c.fresh = false
	return nil
}

func protectedShape(path string) (database, other bool) {
	base := strings.ToLower(filepath.Base(path))
	if strings.HasSuffix(base, "-wal") || strings.HasSuffix(base, "-shm") {
		return false, true
	}
	if base == DaemonDBFileName || base == QuestDBFileName || base == ProjectDBFileName || strings.HasSuffix(base, ".db") && strings.ToLower(filepath.Base(filepath.Dir(path))) == DirName {
		return true, false
	}
	parts := strings.Split(strings.ToLower(filepath.ToSlash(path)), "/")
	for i, part := range parts {
		if strings.HasPrefix(part, ".store-backup-") || part == "authorities" && i > 0 && parts[i-1] == DirName {
			return false, true
		}
		if part == "maintenance" && i+1 < len(parts) {
			next := parts[i+1]
			if next == "index.json" || next == "enrollment.lock" || len(next) == 64 && strings.Trim(next, "0123456789abcdef") == "" {
				return false, true
			}
		}
	}
	return false, base == "witness.json" || base == "continuity.lock" || base == "continuity.lock.anchor"
}
func (c *CheckedDestination) checkFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	for _, known := range c.protected {
		if os.SameFile(known, info) {
			return ErrProtectedDestination
		}
	}
	if err := RequireRegularSingleLink(info); err != nil {
		return err
	}

	header := make([]byte, 16)
	n, err := f.ReadAt(header, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if string(header[:n]) == "SQLite format 3\x00" {
		return fmt.Errorf("%w: store file", ErrProtectedDestination)
	}
	if info.Size() <= 1<<20 {
		data := make([]byte, info.Size())
		n, e := f.ReadAt(data, 0)
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		if bytes.Contains(data[:n], []byte(`"head"`)) && bytes.Contains(data[:n], []byte(`"previous_checkpoint_digest"`)) {
			return ErrProtectedDestination
		}
	}
	return nil
}

// RequireRegularSingleLink rejects aliases before changing a protected filename.
func RequireRegularSingleLink(info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return ErrProtectedDestination
	}
	native := reflect.ValueOf(info.Sys())
	if native.Kind() == reflect.Pointer && !native.IsNil() {
		native = native.Elem()
	}
	if native.Kind() != reflect.Struct {
		return ErrProtectedDestination
	}
	links := native.FieldByName("Nlink")
	if !links.IsValid() || !links.CanUint() || links.Uint() != 1 {
		return ErrProtectedDestination
	}

	return nil
}
