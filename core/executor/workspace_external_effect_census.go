package executor

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
)

type effectCensus struct {
	identity, format string
	ids, tips, packs []string
}

type effectCensusRead struct {
	effectCensus
	names map[string]bool
	refs  string
}

func (r *effectGraphReader) census(ctx context.Context, ws *Workspace) (effectCensus, error) {
	if err := requireEffectStorePlatform(ctx); err != nil {
		return effectCensus{}, err
	}
	var result effectCensus
	if r.strictFootprint {
		_, _, err := r.strictStoreRead(ctx, ws.RootDir, "object_inventory",
			func(identity, format string, dirs []string, movement *effectObjectStoreView) error {
				r.objectDirs = dirs
				var err error
				result, err = r.censusAttempt(ctx, ws, identity, format, nil, movement)
				return err
			})
		if err != nil {
			return effectCensus{}, effectReadFailure(ctx, "object_inventory", err)
		}
		return result, nil
	}
	var err error
	// Loose publications and timestamp refreshes may be checked once without
	// re-reading packs. Reserve the full re-attempt for a view that still moves.
	extend := true
	for range 2 {
		identity, format, idErr := r.identity(ctx, ws.RootDir)
		if idErr != nil {
			return effectCensus{}, effectReadFailure(ctx, "repository_identity", idErr)
		}
		result, err = r.censusAttempt(ctx, ws, identity, format, &extend, nil)
		if !errors.Is(err, errEffectStoreChanged) || ctx.Err() != nil {
			break
		}
	}
	return result, err
}

func (r *effectGraphReader) censusAttempt(ctx context.Context, ws *Workspace, identity, format string, extend *bool, movement *effectObjectStoreView) (effectCensus, error) {
	root := ws.RootDir
	width := 2 * effectObjectHash(format).Size()
	before, err := readEffectStoreView(ctx, r.objectDirs, width)
	if err != nil {
		return effectCensus{}, effectReadFailure(ctx, "object_inventory", err)
	}
	observed, readErr := r.readCensus(ctx, ws, before, format, movement)
	if movement != nil && readErr != nil {
		return effectCensus{}, readErr
	}
	if ctx.Err() != nil {
		if readErr != nil {
			return effectCensus{}, readErr
		}
		return effectCensus{}, effectReadFailure(ctx, "object_inventory", ctx.Err())
	}
	after, err := r.fenceCensus(ctx, root, identity, before, width)
	if err != nil {
		return effectCensus{}, err
	}
	if after != nil {
		if readErr == nil && extend != nil && *extend && observed.includesVerifiedObjects() {
			changed, changeErr := effectLooseChanges(before, after)
			if changeErr != nil {
				return effectCensus{}, effectReadFailure(ctx, "object_store_fence", changeErr)
			}
			if len(changed) != 0 {
				*extend = false
				return r.extendCensus(ctx, root, identity, format, width, after, changed, observed)
			}
		}
		return effectCensus{}, effectReadFailure(ctx, "object_store_fence", errEffectStoreChanged)
	}
	if readErr != nil {
		return effectCensus{}, readErr
	}
	if !r.strictFootprint {
		if err := observed.reconcile(ctx); err != nil {
			return effectCensus{}, err
		}
	}
	observed.identity, observed.format = identity, format
	return observed.effectCensus, nil
}

func (r *effectGraphReader) fenceCensus(ctx context.Context, root, identity string, before effectStoreView, width int) (effectStoreView, error) {
	afterIdentity, _, err := r.identity(ctx, root)
	if err != nil {
		return nil, effectReadFailure(ctx, "repository_identity", err)
	}
	if identity != afterIdentity {
		return nil, effectReadFailure(ctx, "repository_identity", errors.New("object repository changed during observation"))
	}
	after, err := checkEffectStoreView(ctx, before, r.objectDirs, width)
	return after, effectReadFailure(ctx, "object_store_fence", err)
}

func (r *effectGraphReader) extendCensus(ctx context.Context, root, identity, format string, width int, after, changed effectStoreView, observed effectCensusRead) (effectCensus, error) {
	names, _, err := r.verifyEffectStore(ctx, root, changed, format)
	if err != nil {
		return effectCensus{}, effectReadFailure(ctx, "loose_object_verification", err)
	}
	for id := range names {
		observed.names[id] = true
	}
	for _, id := range observed.ids {
		if !observed.names[id] {
			return effectCensus{}, effectReadFailure(ctx, "object_inventory", errors.New("the Git object inventory disagrees with the published store"))
		}
	}
	if err := observed.verifyRefs(ctx); err != nil {
		return effectCensus{}, err
	}
	observed.ids, err = r.censusObjectIDs(ctx, root)
	if err != nil {
		return effectCensus{}, err
	}
	observed.refs, err = r.censusRefs(ctx, root)
	if err != nil {
		return effectCensus{}, err
	}
	moved, err := r.fenceCensus(ctx, root, identity, after, width)
	if err != nil {
		return effectCensus{}, err
	}
	if moved != nil {
		return effectCensus{}, effectReadFailure(ctx, "object_store_fence", errEffectStoreChanged)
	}
	if err := observed.reconcile(ctx); err != nil {
		return effectCensus{}, err
	}
	observed.identity, observed.format = identity, format
	return observed.effectCensus, nil
}

func (r *effectGraphReader) readCensus(ctx context.Context, ws *Workspace, view effectStoreView, format string, movement *effectObjectStoreView) (observed effectCensusRead, err error) {
	root := ws.RootDir
	observed.ids, err = r.censusObjectIDs(ctx, root)
	if err != nil {
		return observed, err
	}
	observed.names, observed.packs, err = r.verifyEffectStore(ctx, root, view, format)
	if err != nil {
		return observed, effectReadFailure(ctx, "object_inventory", err)
	}
	observed.refs, err = r.censusRefs(ctx, root)
	if err != nil {
		return observed, err
	}
	observed.tips, err = r.verifyOwnedObjects(ctx, ws, format)
	if err != nil {
		return observed, effectReadFailure(ctx, "owned_object_verification", err)
	}
	if r.strictFootprint {
		if err := observed.reconcile(ctx); err != nil {
			return observed, err
		}
		if err := r.integrityWithView(ctx, root, r.objectDirs, movement); err != nil {
			return observed, effectReadFailure(ctx, "object_integrity", err)
		}
	}
	return observed, nil
}

func (r *effectGraphReader) censusObjectIDs(ctx context.Context, root string) ([]string, error) {
	data, err := r.readInventoryInput(ctx, root, nil, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	if err != nil {
		return nil, effectReadFailure(ctx, "object_inventory", err)
	}
	ids, err := effectObjectIDs(data)
	return ids, effectReadFailure(ctx, "object_inventory", err)
}

func (r *effectGraphReader) censusRefs(ctx context.Context, root string) (string, error) {
	refs, err := r.readInventoryInput(ctx, root, nil, "for-each-ref", "--format=%(objectname)")
	return refs, effectReadFailure(ctx, "committed_ref_inventory", err)
}

func (o effectCensusRead) reconcile(ctx context.Context) error {
	if !effectCensusMatches(o.ids, o.names) {
		return effectReadFailure(ctx, "object_inventory", errors.New("the Git object inventory disagrees with the published store"))
	}
	return o.verifyRefs(ctx)
}

func (o effectCensusRead) verifyRefs(ctx context.Context) error {
	for id := range strings.FieldsSeq(o.refs) {
		if !o.names[id] {
			return effectReadFailure(ctx, "committed_ref_inventory", errors.New("committed ref target missing from the object inventory"))
		}
	}
	return nil
}

func (o effectCensusRead) includesVerifiedObjects() bool {
	matched := 0
	for i, id := range o.ids {
		if i > 0 && o.ids[i-1] == id {
			return false
		}
		if o.names[id] {
			matched++
		}
	}
	return matched == len(o.names)
}

func effectCensusMatches(ids []string, names map[string]bool) bool {
	if len(ids) != len(names) {
		return false
	}
	for i, id := range ids {
		if !names[id] || (i > 0 && ids[i-1] == id) {
			return false
		}
	}
	return true
}

// Git enumeration can report a skipped input on stderr and exit successfully.
// Data from such a command never contributes to a complete census.
func (r *effectGraphReader) readInventoryInput(ctx context.Context, root string, input io.Reader, args ...string) (string, error) {
	cmd, stdout, stderr := effectGitCommand(ctx, r.snapshot.git, root, localOnlyGitEnv(r.snapshot.env),
		append([]string{"--no-replace-objects", "-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false"}, args...)...)
	cmd.Stdin = input
	if args[0] == "show-index" {
		// Text index output includes offsets and CRCs as well as object names.
		// Its individual and aggregate limit is the phase's existing aggregate bound.
		stdout.limit = effectAggregateLimit
	}
	err := cmd.Run()
	if err != nil || stdout.overflow || !stderr.Complete() || stderr.Truncated() || stderr.String() != "" {
		return "", effectCommandFailure(ctx, cmd, stderr, err, stdout.overflow)
	}
	r.objectBytes += stdout.Len()
	if r.objectBytes > effectAggregateLimit {
		return "", errEffectAggregateLimit
	}
	return stdout.String(), nil
}

func effectUnverifiedPacks(previous, current []string, strict bool) []string {
	if strict && !slices.ContainsFunc(previous, func(digest string) bool {
		_, found := slices.BinarySearch(current, digest)
		return !found
	}) {
		return nil
	}
	packs := slices.Concat(previous, current)
	slices.Sort(packs)
	return slices.Compact(packs)
}
