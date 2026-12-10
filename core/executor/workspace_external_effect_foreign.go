package executor

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Keep the full inventory in the durable manifest. Each attribution uses
// current worktree evidence, so a later run visit can reclaim an object that
// was previously reachable only from a sibling.
func (r *effectGraphReader) excludeForeignNovel(ctx context.Context, root string, m *effectManifest) *effectManifest {
	if len(m.Novel) == 0 || m.Incomplete {
		return m
	}
	// Optional evidence has a separate aggregate budget and leaves time for
	// the required destination graph reads.
	budget := effectOptions(ctx).EndpointTimeout
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2)
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	proof := effectGraphReader{snapshot: r.snapshot, expectedRoot: root, expectedCommon: m.CommonDir}
	foreign, err := proof.foreignWorktreeTips(bounded, root, m.CommonDir)
	if err != nil || len(foreign) == 0 {
		return m
	}
	slices.Sort(foreign)
	foreignReachable := proof.foreignWorktreeClosure(bounded, root, slices.Compact(foreign))
	if !slices.ContainsFunc(m.Novel, func(id string) bool { return foreignReachable[id] }) {
		return m
	}
	own, err := proof.worktreeRefTips(bounded, root, "HEAD")
	if err != nil {
		return m
	}
	own = append(own, m.Tips...)
	slices.Sort(own)
	ownReachable, err := proof.worktreeClosure(bounded, root, slices.Compact(own))
	if err != nil || bounded.Err() != nil {
		return m
	}
	filtered := *m
	filtered.Novel = slices.DeleteFunc(slices.Clone(m.Novel), func(id string) bool {
		return foreignReachable[id] && !ownReachable[id]
	})
	return &filtered
}

func (r *effectGraphReader) foreignWorktreeTips(ctx context.Context, root, common string) ([]string, error) {
	listing, err := r.read(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	listing, ok := strings.CutSuffix(listing, "\x00\x00")
	if !ok {
		return nil, errors.New("incomplete worktree listing")
	}
	ownRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	var tips []string
	foundOwn := false
	for record := range strings.SplitSeq(listing, "\x00\x00") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		first, properties, separate := strings.Cut(record, "\x00")
		path, ok := strings.CutPrefix(first, "worktree ")
		if !ok || !separate || !filepath.IsAbs(path) {
			return nil, errors.New("invalid registered worktree path")
		}
		if properties == "bare" {
			continue
		}
		branch, prunable, err := effectWorktreeProperties(properties)
		if err != nil {
			return nil, err
		}
		if prunable {
			continue
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		if path == ownRoot {
			foundOwn = true
			continue
		}
		if effectPathWithin(path, ownRoot) {
			continue
		}
		if err := r.verifyForeignWorktree(ctx, path, common); err != nil {
			continue
		}
		headTips, err := r.worktreeRefTips(ctx, path, "HEAD")
		if err != nil {
			continue
		}
		if branch != "" {
			branchTips, err := r.worktreeRefTips(ctx, path, branch)
			if err != nil {
				continue
			}
			headTips = append(headTips, branchTips...)
		}
		tips = append(tips, headTips...)
	}
	if !foundOwn {
		return nil, errors.New("run worktree missing from listing")
	}
	return tips, nil
}

func effectWorktreeProperties(properties string) (branch string, prunable bool, err error) {
	head, rest, _ := strings.Cut(properties, "\x00")
	oid, ok := strings.CutPrefix(head, "HEAD ")
	if !ok || !validResultObjectID(oid) {
		return "", false, errors.New("invalid registered worktree HEAD")
	}
	if rest == "" {
		return "", false, nil
	}
	detached := false
	for property := range strings.SplitSeq(rest, "\x00") {
		key, value, _ := strings.Cut(property, " ")
		switch key {
		case "branch":
			if detached || branch != "" || !strings.HasPrefix(value, "refs/heads/") || !validEffectRefName(value) {
				return "", false, errors.New("invalid registered worktree branch")
			}
			branch = value
		case "detached":
			if detached || branch != "" || property != "detached" {
				return "", false, errors.New("invalid detached worktree record")
			}
			detached = true
		case "prunable":
			prunable = true
		case "locked":
		default:
			return "", false, errors.New("invalid registered worktree property")
		}
	}
	return branch, prunable, nil
}

// A registered path that no longer reaches the run's common directory, or that
// now lies inside the run's own checkout, supplies no foreign evidence.
// Checkout identity itself stays with inspectManagedWorkspace.
func (r *effectGraphReader) verifyForeignWorktree(ctx context.Context, path, common string) error {
	data, err := r.read(ctx, path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	actual, err := filepath.EvalSymlinks(strings.TrimSuffix(data, "\n"))
	if err != nil || actual != common {
		return errors.New("registered worktree identity changed")
	}
	return nil
}

func effectPathWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (r *effectGraphReader) worktreeRefTips(ctx context.Context, root, ref string) ([]string, error) {
	head, err := r.read(ctx, root, "rev-parse", "--verify", ref)
	if err != nil {
		return nil, err
	}
	head = strings.TrimSpace(head)
	if !validResultObjectID(head) {
		return nil, errors.New("invalid worktree ref target")
	}
	log, err := r.read(ctx, root, "reflog", "show", "--format=%H", ref)
	if err != nil {
		return nil, err
	}
	return effectObjectIDs(head + "\n" + log)
}

func (r *effectGraphReader) worktreeClosure(ctx context.Context, root string, tips []string) (map[string]bool, error) {
	payload := strings.Join(tips, "\n") + "\n"
	for attempt := 1; attempt <= maxStrictReadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		idBefore, format, dirsBefore, err := r.identityWithDirs(ctx, root)
		if err != nil {
			return nil, err
		}
		viewBefore, err := snapshotObjectStoreView(dirsBefore)
		if err != nil {
			return nil, err
		}
		// The required inventory already verified the common object graph. Walk
		// both sets here from the run root, under its same local-only Git policy.
		data, readErr := r.readInput(ctx, root, strings.NewReader(payload), "rev-list", "--objects", "--no-object-names", "--missing=error", "--stdin")
		if readErr != nil {
			if r.retryAfterObjectStoreMovement(ctx, root, "worktree_closure", attempt, idBefore, format, viewBefore, readErr) {
				continue
			}
			return nil, readErr
		}
		ids, err := effectObjectIDs(data)
		if err != nil {
			return nil, err
		}
		reachable := effectIDSet(ids)
		for _, tip := range tips {
			if !reachable[tip] {
				return nil, errors.New("incomplete worktree ref graph")
			}
		}
		idAfter, _, _, err := r.identityWithDirs(ctx, root)
		if err != nil {
			return nil, effectDiagnosticMessage(err, "object repository changed during observation")
		}
		if idAfter != idBefore {
			return nil, errors.New("object repository changed during observation")
		}
		slog.Info("external effect strict git read", "read", "worktree_closure", "attempt", attempt, "max_attempts", maxStrictReadAttempts, "outcome", "ok")
		return reachable, nil
	}
	return nil, errors.New("worktree closure attempts exhausted")
}

// Walk readable foreign tips in batches. If a batch fails, isolate the failing
// tips without admitting any objects from its partial traversal.
func (r *effectGraphReader) foreignWorktreeClosure(ctx context.Context, root string, tips []string) map[string]bool {
	if ctx.Err() != nil || r.objectBytes >= effectAggregateLimit {
		return nil
	}
	ids, err := r.worktreeClosure(ctx, root, tips)
	if err == nil || len(tips) <= 1 {
		return ids
	}
	mid := len(tips) / 2
	left := r.foreignWorktreeClosure(ctx, root, tips[:mid])
	right := r.foreignWorktreeClosure(ctx, root, tips[mid:])
	if left == nil {
		return right
	}
	for id := range right {
		left[id] = true
	}
	return left
}
