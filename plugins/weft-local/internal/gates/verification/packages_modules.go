package verification

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
)

// Explicit binary consumers still run from the checkout only.
const moduleOutsideWorkspaceKind = "module_outside_workspace"

// selectionModules resolves a candidate package directory to its module root
// and decides whether `go test` can load it from the checkout root. The go.work
// and go.mod reads are cached for the duration of one selection call.
type selectionModules struct {
	root     string
	uses     map[string]struct{}
	workRead bool
	workErr  bool
	owners   map[string]string
	goFiles  map[string]bool
}

func newSelectionModules(root string) *selectionModules {
	return &selectionModules{
		root:    root,
		owners:  make(map[string]string),
		goFiles: make(map[string]bool),
	}
}

// loadWork reads and parses the checkout's go.work once. The bool result is
// false when a present go.work cannot be read or parsed, which the caller turns
// into the full-suite sentinel. A missing go.work leaves the use set empty, so
// only the checkout root module stays selectable.
func (m *selectionModules) loadWork() bool {
	if m.workRead {
		return !m.workErr
	}
	m.workRead = true
	m.uses = make(map[string]struct{})
	root, err := os.OpenRoot(m.root)
	if err != nil {
		m.workErr = true
		return false
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("go.work")
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		m.workErr = true
		return false
	}
	parsed, err := modfile.ParseWork("go.work", data, nil)
	if err != nil {
		m.workErr = true
		return false
	}
	for _, use := range parsed.Use {
		d := filepath.Clean(use.Path)
		if filepath.IsAbs(d) {
			if base, err := filepath.Abs(m.root); err == nil {
				if rel, err := filepath.Rel(base, d); err == nil {
					d = rel
				}
			}
		}
		m.uses[filepath.ToSlash(d)] = struct{}{}
	}
	return true
}

const unresolvedKind = "module_root_unresolved"
const replacementKind = "module_local_replace_unsupported"

func unresolved(dir string) error {
	return &EnvironmentError{Kind: unresolvedKind, Item: boundedText(dir, 256)}
}

// owner returns the checkout for workspace packages. Missing package
// directories may widen selection, but an unreadable boundary cannot.
func (m *selectionModules) owner(candidate string, manifest bool) (string, error) {
	if !validDir(candidate) {
		return "", unresolved(".")
	}
	root, err := os.OpenRoot(m.root)
	if err != nil {
		return "", unresolved(".")
	}
	defer func() { _ = root.Close() }()
	part := "."
	for _, segment := range strings.Split(candidate, "/") {
		part = filepath.Join(part, segment)
		info, err := root.Lstat(part)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil || !info.IsDir() {
			return "", unresolved(candidate)
		}
	}
	return m.walk(root, candidate, manifest)
}

func (m *selectionModules) walk(root *os.Root, dir string, manifest bool) (string, error) {
	if !manifest {
		if owner, ok := m.owners[dir]; ok {
			return owner, nil
		}
	}
	file := filepath.Join(dir, "go.mod")
	info, err := root.Lstat(file)
	if errors.Is(err, os.ErrNotExist) && dir != "." && !manifest {
		owner, err := m.walk(root, filepath.ToSlash(filepath.Dir(dir)), false)
		if err == nil {
			m.owners[dir] = owner
		}
		return owner, err
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", unresolved(dir)
	}
	owner := "."
	if dir != "." {
		if !m.loadWork() {
			return "", unresolved(dir)
		}
		data, err := root.ReadFile(file)
		if err != nil {
			return "", unresolved(dir)
		}
		mod, err := modfile.Parse(file, data, nil)
		if err != nil || mod.Module == nil {
			return "", unresolved(dir)
		}
		if _, member := m.uses[dir]; !member {
			for _, r := range mod.Replace {
				if r.New.Version == "" {
					return "", &EnvironmentError{Kind: replacementKind, Item: boundedText(dir, 256)}
				}
			}
			owner = dir
		}
	}
	m.owners[dir] = owner
	return owner, nil
}

func (m *selectionModules) ownerHasGo(candidate string) bool {
	absDir := filepath.Join(m.root, filepath.FromSlash(candidate))
	if known, ok := m.goFiles[absDir]; ok {
		return known
	}
	has := false
	if entries, err := os.ReadDir(absDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
				has = true
				break
			}
		}
	}
	m.goFiles[absDir] = has
	return has
}

// testdataOwner returns the directory that owns the first testdata component in
// file's path. Go never treats a testdata directory as a package; the tests that
// use its fixtures live in that owner.
func testdataOwner(file string) (string, bool) {
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(file)))
	parts := strings.Split(dir, "/")
	for i, part := range parts {
		if part != "testdata" {
			continue
		}
		if i == 0 {
			return ".", true
		}
		return strings.Join(parts[:i], "/"), true
	}
	return "", false
}
