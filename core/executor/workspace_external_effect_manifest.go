package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/core/jsonstrict"
)

type effectManifest struct {
	Version                                                 int
	Profile                                                 string `json:",omitempty"`
	RunID, WorkspaceID, CommonDir, Branch, Identity, Format string
	Attempt                                                 uint64
	Baseline, Novel, Tips                                   []string
	Incomplete                                              bool                     `json:",omitempty"`
	UnverifiedPacks                                         []string                 `json:",omitempty"`
	Authority                                               *effectAuthorityEvidence `json:",omitempty"`
}

// Shared by manifests and graph metadata: bounded, regular, no symlink leaf.
func readEffectFile(path string, limit int64, private bool) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit || (private && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("unsafe or oversized observation file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, errors.New("observation file identity changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("observation file unreadable or oversized")
	}
	return data, nil
}

func effectManifestPath(root, digest string) (string, error) {
	if len(digest) != 64 || !validResultObjectID(digest) {
		return "", errors.New("invalid attribution manifest digest")
	}
	return filepath.Join(filepath.Dir(root), "attribution-"+digest+".json"), nil
}

func readEffectManifest(record *WorktreeRecord) (*effectManifest, error) {
	e := record.ExternalEffect
	if e == nil || !validEffectAttributionVersion(e.AttributionVersion) {
		return nil, errors.New("attribution version unavailable")
	}
	path, err := effectManifestPath(record.RootDir, e.ManifestDigest)
	if err != nil {
		return nil, err
	}
	data, err := readEffectFile(path, effectAggregateLimit, true)
	if err != nil {
		return nil, errors.New("attribution manifest unavailable")
	}
	var m effectManifest
	// Decode under the same limit the file was read under: a large repository's
	// baseline inventory exceeds jsonstrict's default.
	if err := jsonstrict.Decode(data, &m, jsonstrict.WithMaxBytes(effectAggregateLimit)); err != nil {
		return nil, errors.New("attribution manifest invalid")
	}
	if effectDigest(m) != e.ManifestDigest || m.Version != e.AttributionVersion || m.RunID != record.RunID || m.WorkspaceID != record.WorkspaceID || m.CommonDir != record.CommonDir || m.Branch != record.Branch || m.Identity == "" || (m.Format != "sha1" && m.Format != "sha256") {
		return nil, errors.New("attribution manifest identity mismatch")
	}
	if err := validateEffectAuthority(record, &m); err != nil {
		return nil, err
	}
	for _, ids := range [][]string{m.Baseline, m.Novel, m.Tips} {
		if !slices.IsSorted(ids) {
			return nil, errors.New("invalid attribution object inventory")
		}
		for i, id := range ids {
			if !validResultObjectID(id) || (m.Format == "sha1" && len(id) != 40) || (m.Format == "sha256" && len(id) != 64) || (i > 0 && ids[i-1] == id) {
				return nil, errors.New("invalid attribution object identity")
			}
		}
	}
	for i, digest := range m.UnverifiedPacks {
		if !effectHex(digest, 64) || (i > 0 && m.UnverifiedPacks[i-1] >= digest) {
			return nil, errors.New("invalid attribution pack evidence")
		}
	}
	return &m, nil
}

func checkEffectManifest(record *WorktreeRecord) error {
	if record.Version < 5 || record.ExternalEffect == nil || record.ExternalEffect.Status == "unstarted" {
		return nil
	}
	_, err := readEffectManifest(record)
	return err
}

func validatePendingEffectManifest(ws *Workspace, lease LeaseRef, marker *ExternalEffectRecord) error {
	r, err := managedWorkspaceIdentity(ws, lease)
	if err != nil {
		return err
	}
	if !r.ExternalEffect.matchesPending(marker) {
		return errors.New("pending attribution evidence changed")
	}
	_, err = readEffectManifest(r)
	return err
}

// Only the existing finalization owner calls this after checked tree removal.
func clearEffectManifests(record *WorktreeRecord) error {
	dir := filepath.Dir(record.RootDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		digest := strings.TrimSuffix(strings.TrimPrefix(name, "attribution-"), ".json")
		path, err := effectManifestPath(record.RootDir, digest)
		if err != nil || filepath.Base(path) != name {
			continue
		}
		if _, err := readEffectFile(path, effectAggregateLimit, true); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

func writeEffectManifest(root string, m *effectManifest) (string, error) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil || len(data)+1 > effectAggregateLimit {
		return "", errors.New("attribution manifest exceeded byte limit")
	}
	digest := effectDigest(m)
	path, err := effectManifestPath(root, digest)
	if err != nil {
		return "", err
	}
	if err := writeWorktreeJSON(path, m); err != nil {
		return "", errors.New("attribution manifest write failed")
	}
	return digest, nil
}

func (r *effectGraphReader) footprint(ctx context.Context, ws *Workspace, lease TaskLease, previous *effectManifest) (*effectManifest, error) {
	r.expectedRoot, r.expectedCommon = ws.RootDir, ws.ManagedIdentity.RepositoryCommonDir
	observed, err := r.census(ctx, ws)
	if err != nil {
		return nil, err
	}
	m := &effectManifest{Version: effectAttributionVersionV1, RunID: ws.RunID, WorkspaceID: ws.ID, CommonDir: ws.ManagedIdentity.RepositoryCommonDir, Branch: strings.TrimPrefix(ws.ManagedIdentity.Branch, "refs/heads/"), Identity: observed.identity, Format: observed.format, Attempt: lease.Run.Attempt, Baseline: observed.ids}
	var previousPacks []string
	if previous != nil {
		if previous.Identity != observed.identity || previous.Format != observed.format || previous.Attempt != m.Attempt {
			return nil, effectReadFailure(ctx, "repository_identity", errors.New("attribution repository or attempt changed"))
		}
		previousPacks = previous.UnverifiedPacks
		m.Baseline = previous.Baseline
		m.Novel = slices.Clone(previous.Novel)
		m.Tips = slices.Clone(previous.Tips)
		m.Incomplete = previous.Incomplete
		baseline := effectIDSet(m.Baseline)
		for _, id := range observed.ids {
			if !baseline[id] {
				m.Novel = append(m.Novel, id)
			}
		}
	}
	m.UnverifiedPacks = effectUnverifiedPacks(previousPacks, observed.packs, r.strictFootprint)
	r.unverifiedCensus = r.strictFootprint && len(m.UnverifiedPacks) > 0
	m.Tips = append(m.Tips, observed.tips...)
	slices.Sort(m.Tips)
	m.Tips = slices.Compact(m.Tips)
	slices.Sort(m.Novel)
	m.Novel = slices.Compact(m.Novel)
	return m, nil
}

func effectIDSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func loadEffectFootprint(ctx context.Context, r *effectGraphReader, ws *Workspace, lease TaskLease) (*effectManifest, string, error) {
	record, err := managedWorkspaceIdentity(ws, ProvisionOptsFromLease(lease).Lease)
	if err != nil {
		return nil, "", effectReadFailure(ctx, "workspace_identity", err)
	}
	var previous *effectManifest
	if record.ExternalEffect.Status != "unstarted" {
		previous, err = readEffectManifest(record)
		if err != nil {
			return nil, "", effectReadFailure(ctx, "attribution_manifest", err)
		}
	}
	m, err := r.footprint(ctx, ws, lease, previous)
	if err != nil {
		return nil, "", err
	}
	return m, record.ExternalEffect.ManifestDigest, nil
}
