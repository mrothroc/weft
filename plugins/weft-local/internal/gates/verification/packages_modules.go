package verification

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
)

// moduleOutsideWorkspaceKind names the refusal for a change in a module that
// neither the checkout root nor a go.work member can load.
const moduleOutsideWorkspaceKind = "module_outside_workspace"

// selectionModules resolves a candidate package directory to its module root
// and decides whether `go test` can load it from the checkout root. The go.work
// and go.mod reads are cached for the duration of one selection call.
type selectionModules struct {
	root     string
	uses     map[string]struct{}
	workRead bool
	workErr  bool
	hasMod   map[string]bool
	goFiles  map[string]bool
}

func newSelectionModules(root string) *selectionModules {
	return &selectionModules{
		root:    root,
		hasMod:  make(map[string]bool),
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
		m.uses[filepath.ToSlash(filepath.Clean(use.Path))] = struct{}{}
	}
	return true
}

// outside reports whether candidate's module root is outside the workspace,
// together with that module root's checkout-relative directory. A missing
// go.mod at all keeps today's behaviour and selects the directory.
func (m *selectionModules) outside(candidate string) (string, bool) {
	absDir := filepath.Join(m.root, filepath.FromSlash(candidate))
	root := m.moduleRoot(absDir)
	if root == "" || sameDir(root, m.root) {
		return "", false
	}
	rel, err := filepath.Rel(m.root, root)
	if err != nil {
		rel = root
	} else {
		rel = filepath.ToSlash(rel)
	}
	if _, member := m.uses[rel]; member {
		return "", false
	}
	return rel, true
}

// moduleRoot walks from absDir up to the checkout root inclusive and returns
// the nearest directory holding a go.mod, or "" when none does.
func (m *selectionModules) moduleRoot(absDir string) string {
	for d := filepath.Clean(absDir); ; {
		if m.hasGoMod(d) {
			return d
		}
		if sameDir(d, m.root) {
			return ""
		}
		parent := filepath.Dir(d)
		if parent == d {
			return ""
		}
		d = parent
	}
}

func (m *selectionModules) hasGoMod(absDir string) bool {
	if known, ok := m.hasMod[absDir]; ok {
		return known
	}
	info, err := os.Stat(filepath.Join(absDir, "go.mod"))
	known := err == nil && info.Mode().IsRegular()
	m.hasMod[absDir] = known
	return known
}

// ownerHasGo reports whether a testdata owner directory exists and holds any
// Go file; without one the tests that use the fixtures live nowhere Go can run.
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

func sameDir(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}
