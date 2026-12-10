package codereview

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/sourcefile"
)

// ErrPathCollision reports that two caller paths collapse to the same route
// payload key.
var ErrPathCollision = errors.New("review path collision: distinct inputs normalize to the same wire key")

// File is the codereview route name for the canonical sourcefile.File. Files
// are normalized to map[string]string before any marshaling, so the alias's
// json tags are inert here.
type File = sourcefile.File

// NewArtifact builds the provider route artifact from plugin-owned input.
func NewArtifact(files []File, root, guidance, projectID, releaseID string) (Artifact, error) {
	body, primaryPath, err := normalizeFiles(files, root)
	if err != nil {
		return Artifact{}, err
	}
	if len(body) == 0 {
		return Artifact{}, fmt.Errorf("code review artifact: no files")
	}
	return NewArtifactFromFiles(body, primaryPath, guidance, projectID, releaseID)
}

// ExpectedSHA computes the source digest over the same bytes NewArtifact
// routes to the provider.
func ExpectedSHA(files []File, root, guidance, projectID, releaseID string) (string, error) {
	body, primaryPath, err := normalizeFiles(files, root)
	if err != nil {
		return "", err
	}
	if len(body) == 0 {
		return "", nil
	}
	payload, err := MarshalInline(body, primaryPath, guidance, projectID, releaseID)
	if err != nil {
		return "", fmt.Errorf("marshal expected code review payload: %w", err)
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func normalizeFiles(files []File, root string) (map[string]string, string, error) {
	if len(files) == 0 {
		return nil, "", nil
	}
	out := make(map[string]string, len(files))
	firstPath := make(map[string]string, len(files))
	var primaryPath string
	for _, f := range files {
		if f.Path == "" {
			continue
		}
		key := normalizePath(root, f.Path)
		if prior, dup := firstPath[key]; dup {
			return nil, "", fmt.Errorf(
				"%w: key=%q first=%q second=%q (both inputs normalize to the same wire key; caller must deduplicate before marshaling)",
				ErrPathCollision, key, prior, f.Path,
			)
		}
		firstPath[key] = f.Path
		out[key] = f.Content
		if primaryPath == "" {
			primaryPath = key
		}
	}
	if len(out) == 0 {
		return nil, "", nil
	}
	return out, primaryPath, nil
}

func normalizePath(root, path string) string {
	if strings.TrimSpace(root) == "" {
		return filepath.ToSlash(path)
	}
	absRoot, rootErr := filepath.Abs(root)
	if rootErr != nil {
		absRoot = root
	}
	absPath, pathErr := filepath.Abs(path)
	if pathErr != nil {
		absPath = path
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return filepath.ToSlash(path)
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash == ".." || strings.HasPrefix(relSlash, "../") {
		return filepath.ToSlash(path)
	}
	return relSlash
}
