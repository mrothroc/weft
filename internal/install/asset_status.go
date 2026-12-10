package install

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Asset state tokens. INDEX_ABSENT and EMPTY_INDEX are adjacent and must not be
// confused: INDEX_ABSENT means the managed index file is absent; EMPTY_INDEX means
// the file is present and has zero entries. Word order is deliberately asymmetric;
// EMPTY_INDEX is not renamed here because it collides with nothing.
const (
	AssetStateInSync          = "IN_SYNC"
	AssetStateChangesRequired = "CHANGES_REQUIRED"
	AssetStateError           = "ERROR"
	AssetStateIndexAbsent     = "INDEX_ABSENT"
	AssetStateEmptyIndex      = "EMPTY_INDEX"
)

// AssetStates returns the five emitted asset states in a stable order.
func AssetStates() []string {
	return []string{
		AssetStateInSync,
		AssetStateChangesRequired,
		AssetStateError,
		AssetStateIndexAbsent,
		AssetStateEmptyIndex,
	}
}

// AssetStatus describes a comparison without writing client assets or their index.
// State is one of AssetStates. INDEX_ABSENT is an absent index file; EMPTY_INDEX is
// a present index with zero entries.
type AssetStatus struct {
	State string
	// Index is non-nil on every *AssetStatus returned with a nil error.
	// InspectClaudeCodeAssets upholds this via readManagedIndexPresence: an
	// absent index file yields a non-nil empty index, and every nil-index
	// return carries an error that InspectClaudeCodeAssets returns before
	// constructing a status. Callers such as printAssetStatus rely on it and
	// dereference without a nil check by design; a nil guard there would be
	// dead code for a state no path reaches.
	// TestInspectClaudeCodeAssetsIndexNeverNilWithoutError pins this contract.
	Index    *ManagedIndex
	Findings []AssetFinding
}

// AssetFinding identifies a discrepancy or an informational unmanaged entry.
type AssetFinding struct {
	Kind   string
	Path   string
	Source string
	Reason string
}

// InspectClaudeCodeAssets uses the install planner with drift protection enabled.
// It does not register MCP or apply the plan. Source discovery belongs to the caller.
func InspectClaudeCodeAssets(ctx AssetContext, reader func(string, string) ([]byte, error)) (*AssetStatus, error) {
	ins := &claudeCodeInstaller{}
	path, err := ins.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	idx, present, err := readManagedIndexPresence(path)
	if err != nil {
		return nil, err
	}
	result := &AssetStatus{State: AssetStateInSync, Index: idx}
	if !present {
		result.State = AssetStateIndexAbsent
	} else if len(idx.Entries) == 0 {
		result.State = AssetStateEmptyIndex
	}
	root, err := ins.assetRoot(ctx)
	if err != nil {
		return nil, err
	}
	unmanaged, err := unmanagedClaudeSkills(root, idx)
	if err != nil {
		return nil, err
	}
	result.Findings = unmanaged
	if result.State != AssetStateInSync {
		return result, nil
	}
	ctx.Force = false
	plan, err := ins.PlanAssets(ctx, reader)
	if err != nil {
		return nil, err
	}
	previous := indexByPath(idx)
	add := func(kind, path string, entry IndexEntry, reason string) {
		result.Findings = append(result.Findings, AssetFinding{Kind: kind, Path: path, Source: entry.SourcePlugin + "/" + entry.SourceID, Reason: reason})
		result.State = AssetStateChangesRequired
	}
	for _, w := range plan.Writes {
		kind := "NEW"
		if _, ok := previous[w.Path]; ok {
			hash, e := readDiskHash(w.Path)
			if e != nil {
				return nil, e
			}
			if hash == "" {
				kind = "MISSING"
			} else {
				kind = "STALE"
			}
		}
		add(kind, w.Path, w.Entry, "desired rendered content differs")
	}
	for _, r := range plan.Removals {
		add("OBSOLETE", r.Path, r.Entry, r.Reason)
	}
	for _, d := range plan.Drift {
		kind := "DRIFT"
		if _, ok := previous[d.Path]; !ok {
			kind = "CONFLICT"
		}
		add(kind, d.Path, d.Entry, d.Reason)
	}
	// Claude Code supports both skills and slash commands; its planner never
	// emits Skipped today. Fail evaluation if future coverage becomes incomplete.
	for _, s := range plan.Skipped {
		add("SKIPPED", "", IndexEntry{SourcePlugin: s.SourcePlugin, SourceID: s.SourceID}, s.Reason)
	}
	if len(plan.Skipped) > 0 {
		result.State = AssetStateError
	}
	sort.Slice(result.Findings, func(i, j int) bool {
		a, b := result.Findings[i], result.Findings[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Kind < b.Kind
	})
	return result, nil
}

func unmanagedClaudeSkills(root string, idx *ManagedIndex) ([]AssetFinding, error) {
	dir := filepath.Join(root, "skills")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list unmanaged skills: %w", err)
	}
	managed := indexByPath(idx)
	var findings []AssetFinding
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		candidate := path
		reason := "ownership unknown; not touched"
		if entry.IsDir() {
			candidate = filepath.Join(path, "SKILL.md")
		} else if strings.HasSuffix(entry.Name(), ".md") {
			reason = "legacy flat layout; ownership unknown; not touched"
		}
		if _, ok := managed[candidate]; ok {
			continue
		}
		findings = append(findings, AssetFinding{Kind: "UNMANAGED", Path: path, Reason: reason})
	}
	return findings, nil
}
