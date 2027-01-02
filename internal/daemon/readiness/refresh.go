package readiness

import (
	"errors"
	"os"
	"slices"

	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/internal/plugin"
)

const lockName = "weft-readiness.lock"

var errRefresh = errors.New("cannot confirm quiet refresh")

// Keep the inode in place across callers. Replacing it would allow two
// independent owners to lock the same repository.
func lock(dir string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	prior, e := root.Lstat(lockName)
	if e != nil && !errors.Is(e, os.ErrNotExist) || e == nil && !prior.Mode().IsRegular() {
		return nil, errRefresh
	}
	f, err := pathutil.OpenOrCreateRootFile(root, lockName, os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	held, err := plugin.TryExclusiveFileLock(f)
	info, statErr := f.Stat()
	current, pathErr := root.Lstat(lockName)
	if err != nil || !held || statErr != nil || pathErr != nil || !info.Mode().IsRegular() || !os.SameFile(info, current) || prior != nil && !os.SameFile(prior, info) {
		return nil, errors.Join(errRefresh, err, statErr, pathErr, f.Close())
	}
	return f, nil
}

// refresh owns all exclusion. No lock escapes to the proof or admission.
func (g repositoryPair) refresh() (tip string, err error) {
	dirs := []string{g.common, g.Mirror}
	slices.Sort(dirs)
	for _, dir := range dirs {
		f, e := lock(dir)
		if e != nil {
			return "", e
		}
		defer func() { err = errors.Join(err, f.Close()) }()
	}
	guard, e := g.AcquireRunGuard(g.ctx, g.Clone)
	if guard.Release == nil {
		return "", errRefresh
	}
	defer func() { err = errors.Join(err, guard.Release()) }()
	if e != nil || !guard.Drained || guard.Clone != g.Clone || !g.safe() {
		return "", errRefresh
	}
	tip = g.advertised()
	if tip == "" || !g.fetch(g.Mirror, g.Upstream, g.branch+":"+g.branch) ||
		!g.matches(g.Mirror, tip, "rev-parse", "--verify", g.branch) {
		return "", errRefresh
	}
	if !g.fetch(g.Clone, g.Mirror, g.branch) ||
		!g.matches(g.Clone, tip, "rev-parse", "--verify", "FETCH_HEAD") || !g.intact(g.Clone) {
		return "", errRefresh
	}
	if _, ok := g.read(g.Clone, "merge", "--ff-only", "--no-autostash", "--no-overwrite-ignore", tip); !ok {
		return "", errRefresh
	}
	return tip, nil
}

func (g repositoryPair) fetch(dir, source, ref string) bool {
	// Ignore the mirror's usual forced wildcard mapping. In the checkout
	// fetch into FETCH_HEAD only, leaving branch movement to --ff-only.
	_, ok := g.read(dir, "fetch", "--quiet", "--no-tags", "--no-prune", "--no-recurse-submodules", "--refmap=", "--", source, ref)
	return ok
}
