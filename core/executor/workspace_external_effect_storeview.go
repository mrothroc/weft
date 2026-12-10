package executor

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const effectLooseViewCap = 65536

type effectPackKey struct {
	dir, name string
}

type effectPackEntry struct {
	info    os.FileInfo
	size    int64
	modNano int64
}

type effectShardKey struct {
	dir, shard string
}

type effectLooseShard struct {
	count int
	names []string
}

// effectObjectStoreView captures the published pack files and loose object
// layout across a repository's canonical object directories (primary plus
// alternates). It never opens or reads object contents.
type effectObjectStoreView struct {
	packs    map[effectPackKey]effectPackEntry
	shards   map[effectShardKey]effectLooseShard
	volatile bool
	capped   bool
}

func snapshotObjectStoreView(objectDirs []string) (*effectObjectStoreView, error) {
	view := &effectObjectStoreView{
		packs:  make(map[effectPackKey]effectPackEntry),
		shards: make(map[effectShardKey]effectLooseShard),
	}
	totalLoose := 0
	for _, dir := range objectDirs {
		if err := snapshotObjectDirPacks(view, dir); err != nil {
			return nil, err
		}
		if err := snapshotObjectDirLoose(view, dir, &totalLoose); err != nil {
			return nil, err
		}
	}
	return view, nil
}

func snapshotObjectDirPacks(view *effectObjectStoreView, dir string) error {
	packDir := filepath.Join(dir, "pack")
	entries, err := os.ReadDir(packDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isPublishedPackArtifact(name) {
			continue
		}
		info, err := os.Lstat(filepath.Join(packDir, name))
		if os.IsNotExist(err) {
			view.volatile = true
			continue
		}
		if err != nil {
			return err
		}
		view.packs[effectPackKey{dir: dir, name: name}] = effectPackEntry{
			info:    info,
			size:    info.Size(),
			modNano: info.ModTime().UnixNano(),
		}
	}
	return nil
}

func snapshotObjectDirLoose(view *effectObjectStoreView, dir string, totalLoose *int) error {
	topEntries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range topEntries {
		shardName := entry.Name()
		if !isLooseShardName(shardName) {
			continue
		}
		if entry.Type() != 0 && !entry.IsDir() {
			continue
		}
		shardEntries, err := os.ReadDir(filepath.Join(dir, shardName))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			// A non-directory file named with two hex chars is not a loose shard.
			if info, statErr := os.Lstat(filepath.Join(dir, shardName)); statErr == nil && !info.IsDir() {
				continue
			}
			return err
		}
		var names []string
		count := 0
		for _, leaf := range shardEntries {
			name := leaf.Name()
			if !isLooseObjectLeaf(name) {
				continue
			}
			count++
			if !view.capped {
				names = append(names, name)
			}
		}
		if count == 0 {
			continue
		}
		*totalLoose += count
		if !view.capped && *totalLoose > effectLooseViewCap {
			view.capped = true
			names = nil
			for k, existing := range view.shards {
				existing.names = nil
				view.shards[k] = existing
			}
		}
		if !view.capped && !slices.IsSorted(names) {
			slices.Sort(names)
		}
		view.shards[effectShardKey{dir: dir, shard: shardName}] = effectLooseShard{
			count: count,
			names: names,
		}
	}
	return nil
}

func isPublishedPackArtifact(name string) bool {
	if name == "multi-pack-index" {
		return true
	}
	if !strings.HasPrefix(name, "pack-") {
		return false
	}
	return strings.HasSuffix(name, ".pack") ||
		strings.HasSuffix(name, ".idx") ||
		strings.HasSuffix(name, ".rev") ||
		strings.HasSuffix(name, ".bitmap") ||
		strings.HasSuffix(name, ".mtimes")
}

func isLooseShardName(name string) bool {
	return len(name) == 2 && isLowerHex(name[0]) && isLowerHex(name[1])
}

func isLooseObjectLeaf(name string) bool {
	if len(name) != 38 && len(name) != 62 {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isLowerHex(name[i]) {
			return false
		}
	}
	return true
}

func isLowerHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
}

// objectStoreViewMoved proves whether published pack artifacts changed or any
// previously present loose object disappeared between two snapshots. Adding
// new loose objects alone never counts as movement.
func objectStoreViewMoved(before, after *effectObjectStoreView) (bool, string) {
	if before == nil || after == nil {
		return false, "none"
	}
	if before.volatile || after.volatile {
		return true, "pack_vanished"
	}
	packChanged := len(before.packs) != len(after.packs)
	if !packChanged {
		for key, b := range before.packs {
			a, ok := after.packs[key]
			if !ok || !os.SameFile(b.info, a.info) || b.size != a.size || b.modNano != a.modNano {
				packChanged = true
				break
			}
		}
	}
	looseRemoved := false
	for key, b := range before.shards {
		a := after.shards[key]
		if a.count < b.count {
			looseRemoved = true
			break
		}
		if !before.capped && !after.capped && len(b.names) > 0 {
			if looseNamesRemoved(b.names, a.names) {
				looseRemoved = true
				break
			}
		}
	}
	switch {
	case packChanged && looseRemoved:
		return true, "pack_and_loose_changed"
	case packChanged:
		return true, "pack_changed"
	case looseRemoved:
		return true, "loose_pruned"
	default:
		return false, "none"
	}
}

// looseNamesRemoved reports whether any sorted name in before is absent from sorted after.
func looseNamesRemoved(before, after []string) bool {
	j := 0
	for _, want := range before {
		for j < len(after) && after[j] < want {
			j++
		}
		if j == len(after) || after[j] != want {
			return true
		}
		j++
	}
	return false
}
