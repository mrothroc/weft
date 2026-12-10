package docs

import (
	"errors"
	"io/fs"
	"path"
)

// CompareBundledReference uses an immutable filesystem supplied by composition.
// parse decodes provider-neutral topic declarations; duplicate declarations are
// ambiguous even when their bytes happen to match.
func CompareBundledReference(files fs.FS, topic, source string, parse func([]byte) (string, map[string][]string, error)) (string, *BundledReference, string) {
	entries, err := fs.ReadDir(files, "staged")
	if err != nil {
		return "unavailable", nil, err.Error()
	}
	var refs []BundledReference
	var bodies []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		root := path.Join("staged", entry.Name())
		data, err := fs.ReadFile(files, path.Join(root, "plugin.yaml"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "unavailable", nil, err.Error()
		}
		owner, topics, err := parse(data)
		if err != nil {
			return "unavailable", nil, err.Error()
		}
		for _, p := range topics[topic] {
			body, err := fs.ReadFile(files, path.Join(root, p))
			if err != nil {
				return "unavailable", nil, err.Error()
			}
			refs = append(refs, BundledReference{Owner: owner, ResolvedPath: "embed://bundled/" + path.Join(root, p), SourceSHA256: Digest(string(body))})
			bodies = append(bodies, string(body))
		}
	}
	if len(refs) == 0 {
		return "unavailable", nil, "No bundled declaration for topic."
	}
	if len(refs) > 1 {
		return "ambiguous", nil, "Multiple bundled declarations for topic."
	}
	if source == bodies[0] {
		return "same", &refs[0], ""
	}
	return "different", &refs[0], ""
}
