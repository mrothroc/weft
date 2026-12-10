package runtimepath

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type adhocLayoutKey struct{}

// WithAdhocLayout carries the enrolled host's runtime layout into ad hoc execution.
func WithAdhocLayout(ctx context.Context, layout Layout) context.Context {
	return context.WithValue(ctx, adhocLayoutKey{}, layout)
}

func AdhocLayoutFromContext(ctx context.Context) (Layout, bool) {
	layout, ok := ctx.Value(adhocLayoutKey{}).(Layout)
	return layout, ok
}

// OpenPhysicalRoot opens the existing runtime root. The default can have a HOME
// alias above it. The runtime directory itself must be a real owned directory.
func (l Layout) OpenPhysicalRoot() (*os.Root, error) {
	if !filepath.IsAbs(l.Root) || filepath.Clean(l.Root) != l.Root || filepath.Dir(l.Root) == l.Root {
		return nil, fmt.Errorf("invalid runtime root %q", l.Root)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(l.Root))
	if err != nil {
		return nil, err
	}
	path := filepath.Join(parent, filepath.Base(l.Root))
	if l.Overridden && path != l.Root {
		return nil, fmt.Errorf("runtime root changed physical location: %q", l.Root)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !rootOwnedByUser(info) || (l.Overridden && info.Mode().Perm() != 0700) {
		return nil, fmt.Errorf("runtime root is not an owned directory with the expected permissions: %q", path)
	}
	return openSameDirectory(path, info)
}

func openSameDirectory(path string, info os.FileInfo) (*os.Root, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) || opened.Mode() != info.Mode() || !rootOwnedByUser(opened) {
		_ = root.Close()
		return nil, fmt.Errorf("directory changed while opening %q", path)
	}
	return root, nil
}

// EnsurePrivateChild creates or adopts a single real 0700 directory below an
// open directory. Refuse aliases even when their destination is inside root.
func EnsurePrivateChild(root *os.Root, name string) error {
	if !filepath.IsLocal(name) || name == "." || filepath.Base(name) != name {
		return fmt.Errorf("invalid private child directory %q", name)
	}
	path := filepath.Join(root.Name(), name)
	if err := root.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create private directory %q: %w", path, err)
	}
	info, err := root.Lstat(name)
	if err != nil {
		return fmt.Errorf("inspect private directory %q: %w", path, err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || !rootOwnedByUser(info) {
		return fmt.Errorf("private directory must be real, owned by the current user and 0700: %q", path)
	}
	child, err := root.OpenRoot(name)
	if err != nil {
		return fmt.Errorf("open private directory %q: %w", path, err)
	}
	defer func() { _ = child.Close() }()
	opened, err := child.Stat(".")
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm() != 0700 || !rootOwnedByUser(opened) {
		return fmt.Errorf("private directory changed while opening %q", path)
	}
	return nil
}
