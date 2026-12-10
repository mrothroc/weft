package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	authPath    = "auth.json"
	journalDir  = "runtime/maintenance"
	journalPath = journalDir + "/index.json"
)

type homeManifest map[string]homeEntry

type homeEntry struct {
	Type        string    `json:"type"`
	Mode        uint32    `json:"mode"`
	UID         uint32    `json:"uid"`
	GID         uint32    `json:"gid"`
	Size        int64     `json:"size"`
	MTime       time.Time `json:"mtime"`
	CTime       time.Time `json:"ctime"`
	Device      uint64    `json:"device"`
	Inode       uint64    `json:"inode"`
	LinkTarget  string    `json:"link_target,omitempty"`
	ContentHash string    `json:"content_sha256,omitempty"`
}

type observedChange struct {
	Path   string `json:"path"`
	Change string `json:"change"`
}

type homeChange struct {
	observedChange
	Class  string     `json:"class"`
	Reason string     `json:"reason"`
	Before *homeEntry `json:"before,omitempty"`
	After  *homeEntry `json:"after,omitempty"`
}

type homeAssessment struct {
	Verdict     string       `json:"verdict"`
	Reason      string       `json:"reason"`
	Source      string       `json:"source"`
	Observation string       `json:"observation,omitempty"`
	Changes     []homeChange `json:"changes"`
}

var errHomeSnapshotChanged = errors.New("home state changed while reading manifest")

func snapshotHome(root string) (homeManifest, error) {
	// Shared-host journal updates can replace an entry while it is being
	// read. Retry a fresh observation before declaring it incomplete.
	for range 3 {
		manifest, err := readHomeManifest(root)
		if !errors.Is(err, errHomeSnapshotChanged) && !errors.Is(err, os.ErrNotExist) {
			return manifest, err
		}
	}
	return nil, errHomeSnapshotChanged
}

func readHomeManifest(root string) (homeManifest, error) {
	initial, err := fileStamp(root)
	if errors.Is(err, os.ErrNotExist) {
		return homeManifest{}, nil
	}
	if err != nil || initial.Type != "directory" {
		return nil, errors.New("home state root is not a readable physical directory")
	}
	manifest := make(homeManifest)
	err = filepath.WalkDir(root, func(path string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry, err := fileStamp(path)
		if err != nil {
			return err
		}
		stamp := entry
		switch entry.Type {
		case "file":
			entry.ContentHash, err = hashHomeFile(path)
		case "symlink":
			entry.LinkTarget, err = os.Readlink(path)
		}
		if err != nil {
			return err
		}
		after, err := fileStamp(path)
		if err != nil || stamp != after {
			return errHomeSnapshotChanged
		}
		manifest[filepath.ToSlash(relative)] = entry
		return nil
	})
	if err != nil {
		return nil, err
	}
	final, err := fileStamp(root)
	if err != nil || initial != final {
		return nil, errHomeSnapshotChanged
	}
	return manifest, nil
}

func hashHomeFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

func compareHome(before, after homeManifest) homeAssessment {
	changes := make(map[string]homeChange)
	for path, initial := range before {
		if final, ok := after[path]; !ok {
			changes[path] = homeChange{observedChange: observedChange{path, "deleted"}, Before: &initial}
		} else if initial != final {
			changes[path] = homeChange{observedChange: observedChange{path, "modified"}, Before: &initial, After: &final}
		}
	}
	for path, final := range after {
		if _, ok := before[path]; !ok {
			changes[path] = homeChange{observedChange: observedChange{path, "created"}, After: &final}
		}
	}
	return classifyHome(changes, "manifest", "")
}

func classifyHome(changes map[string]homeChange, source, observation string) homeAssessment {
	result := homeAssessment{Verdict: "PASS", Reason: "no_non_exempt_change", Source: source, Observation: observation, Changes: []homeChange{}}
	for _, path := range slices.Sorted(maps.Keys(changes)) {
		item := changes[path]
		switch {
		case path == authPath, explainsDirectory(changes, item, ".", authPath):
			item.Class, item.Reason = "exempt", "auth_refresh"
		case path == journalPath, explainsDirectory(changes, item, journalDir, journalPath):
			item.Class, item.Reason = "not_verified", "shared_host_journal"
			if result.Verdict == "PASS" {
				result.Verdict, result.Reason = "NOT VERIFIED", item.Reason
			}
		default:
			item.Class, item.Reason = "finding", "unexpected_home_change"
			result.Verdict, result.Reason = "FAIL", item.Reason
		}
		result.Changes = append(result.Changes, item)
	}
	return result
}

func explainsDirectory(changes map[string]homeChange, item homeChange, dir, child string) bool {
	cause, present := changes[child]
	if item.Path != dir || item.Change != "modified" || !present {
		return false
	}
	if item.Before != nil && item.After != nil {
		before, after := item.Before, item.After
		if before.Type != "directory" || after.Type != "directory" || before.Mode != after.Mode ||
			before.UID != after.UID || before.GID != after.GID || before.Device != after.Device || before.Inode != after.Inode {
			return false
		}
		// An in-place child edit cannot explain a directory entry update.
		if cause.Before != nil && cause.After != nil &&
			cause.Before.Device == cause.After.Device && cause.Before.Inode == cause.After.Inode {
			return false
		}
	}
	for path := range changes {
		if path != dir && path != child && filepath.Dir(path) == dir {
			return false
		}
	}
	return true
}
