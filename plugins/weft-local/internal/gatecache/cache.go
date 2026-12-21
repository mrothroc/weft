// Package gatecache supplies the host's private Go caches to managed gates.
package gatecache

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Paths is a validated pair. Its zero value preserves standalone behavior.
type Paths struct{ Build, Mod string }

// Provider prepares the private pair for an admitted managed workspace.
type Provider func(ctx context.Context, workspace, common string) (Paths, error)

var (
	errUnsafe     = errors.New("check ownership, permissions and location of the runtime host-go-cache directories")
	errOverBudget = errors.New("verification cache at or above limit")
)

// New captures the serving plugin's host inputs. Resolution and creation
// wait until the first managed command, after workspace admission.
func New(inputs runtimepath.Inputs, source string) Provider {
	layoutForGate := sync.OnceValues(inputs.Layout)
	return func(ctx context.Context, workspace, common string) (Paths, error) {
		layout, err := layoutForGate()
		if err != nil || runtimepath.ValidateLayout(layout) != nil {
			return Paths{}, errUnsafe
		}
		root, err := layout.OpenPhysicalRoot()
		if err != nil {
			return Paths{}, errUnsafe
		}
		defer root.Close()
		layout.Root = root.Name()
		path := layout.HostGoCache()
		if executor.ValidateManagedWorktreeLocation(source, common, path) != nil {
			return Paths{}, errUnsafe
		}
		protected := []string{
			workspace, source, common, layout.CodexGoBuildCache(),
			layout.CodexEngineTemp(), filepath.Join(layout.Root, "maintenance"),
		}
		if inputs.Home != "" {
			protected = append(protected,
				filepath.Join(inputs.Home, "go", "pkg", "mod"),
				filepath.Join(inputs.Home, "Library", "Caches", "go-build"),
				filepath.Join(inputs.Home, ".cache", "go-build"),
			)
		}
		for _, other := range protected {
			canonical, err := executor.CanonicalWorktreePath(other)
			if err != nil || contains(path, canonical) || contains(canonical, path) {
				return Paths{}, errUnsafe
			}
		}
		return prepare(ctx, root, filepath.Base(path), 8<<30)
	}
}

func contains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err != nil || filepath.IsLocal(rel)
}

func prepare(ctx context.Context, root *os.Root, name string, limit int64) (Paths, error) {
	if err := ctx.Err(); err != nil {
		return Paths{}, err
	}
	if runtimepath.EnsurePrivateChild(root, name) != nil {
		return Paths{}, errUnsafe
	}
	cache, err := root.OpenRoot(name)
	if err != nil {
		return Paths{}, errUnsafe
	}
	defer cache.Close()
	// An admission limit, not a quota. Concurrent builds can grow the pair.
	var total, build int64
	identities := make(map[string]fs.FileInfo)
	for _, leaf := range []string{"build", "mod"} {
		if runtimepath.EnsurePrivateChild(cache, leaf) != nil {
			return Paths{}, errUnsafe
		}
		info, err := cache.Lstat(leaf)
		if err != nil || !info.IsDir() {
			return Paths{}, errUnsafe
		}
		identities[leaf] = info
		err = fs.WalkDir(cache.FS(), leaf, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil && d.IsDir() {
				return nil
			}
			var entry fs.FileInfo
			if err == nil {
				entry, err = d.Info()
			}
			// Go may concurrently trim individual files.
			if path != leaf && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !entry.Mode().IsRegular() {
				return errUnsafe
			}
			if entry.Size() > math.MaxInt64-total {
				return errUnsafe
			}
			total += entry.Size()
			if leaf == "build" {
				build += entry.Size()
			}
			return nil
		})
		if err != nil {
			return Paths{}, err
		}
	}
	// Recheck the names passed to Go after the potentially long size walk.
	parent, err := cache.Stat(".")
	current, statErr := os.Lstat(cache.Name())
	if err != nil || statErr != nil || !os.SameFile(parent, current) || current.Mode().Perm() != 0700 {
		return Paths{}, errUnsafe
	}
	for leaf, original := range identities {
		now, err := cache.Lstat(leaf)
		if err != nil || !os.SameFile(original, now) || now.Mode().Perm() != 0700 {
			return Paths{}, errUnsafe
		}
	}
	if total >= limit {
		return Paths{}, &budgetError{dir: cache.Name(), build: build, mod: total - build, limit: limit}
	}
	return Paths{filepath.Join(cache.Name(), "build"), filepath.Join(cache.Name(), "mod")}, nil
}

type budgetError struct {
	dir               string
	build, mod, limit int64
}

func (*budgetError) Unwrap() error { return errOverBudget }

func (e *budgetError) Error() string {
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'" }
	summary := fmt.Sprintf("%s uses %d bytes (build %d bytes, mod %d bytes, limit %d bytes). Stop new evaluations and wait for all cache users to exit. ", quote(e.dir), e.build+e.mod, e.build, e.mod, e.limit)
	clean := "GOENV=off GOFLAGS= GOCACHE=" + quote(filepath.Join(e.dir, "build")) + " go clean -cache"
	if e.mod < e.limit {
		return summary + "To clean build only, run " + clean
	}
	return summary + "Modules alone reach the limit. Build cleanup will not suffice. Confirm you can restore dependencies before clearing both caches. Then run " + clean +
		" && GOENV=off GOFLAGS= GOMODCACHE=" + quote(filepath.Join(e.dir, "mod")) + " go clean -modcache"
}

// Apply preserves the caller's filtering. A nil environment normally
// inherits the plugin environment with PWD updated by os/exec.
func (p Paths) Apply(env []string, dir string) []string {
	if p.Build == "" {
		return env
	}
	inherited := env == nil
	if inherited {
		env = os.Environ()
	}
	out := make([]string, 0, len(env)+3)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		if key == "GOCACHE" || key == "GOMODCACHE" || inherited && key == "PWD" {
			continue
		}
		out = append(out, entry)
	}
	if inherited {
		out = append(out, "PWD="+dir)
	}
	return append(out, "GOCACHE="+p.Build, "GOMODCACHE="+p.Mod)
}
