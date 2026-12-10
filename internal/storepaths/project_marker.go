package storepaths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ProjectMarkerFileName names the regular file under DirName that weft init
// publishes. Its presence makes a directory a project, including HOME.
const ProjectMarkerFileName = "project-root"

// ProjectConfigFileName names the project configuration under DirName. A regular
// file at this name is the absent-read initialization marker and, with the
// project marker, marks a directory as an initialized weft project.
const ProjectConfigFileName = "config.json"

// IsProjectRoot reports whether dir is an initialized weft project. Its .weft
// must be a real directory, not a symlink, and then either carry a regular
// project-root/config.json marker or be non-empty. A plugin-only project (for
// example a cloud-backed .weft holding cloud.yaml and daemon.db) is a project
// even without a marker, so its configuration and recorded runs stay reachable.
// The user's home directory counts only with a marker, because ~/.weft is
// user-global state rather than a project. home may be empty; the check has no
// filesystem effects.
func IsProjectRoot(dir, home string) bool {
	state := filepath.Join(dir, DirName)
	info, err := os.Lstat(state)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if regularProjectFile(dir, ProjectMarkerFileName) || regularProjectFile(dir, ProjectConfigFileName) {
		return true
	}
	if sameFile(dir, home) {
		return false
	}
	entries, err := os.ReadDir(state)
	return err == nil && len(entries) > 0
}

func regularProjectFile(dir, name string) bool {
	info, err := os.Lstat(filepath.Join(dir, DirName, name))
	return err == nil && info.Mode().IsRegular()
}

// sameFile reports whether two directory names resolve to the same file. An
// empty or missing home is never the same as dir.
func sameFile(dir, home string) bool {
	if home == "" {
		return false
	}
	d, err := os.Stat(dir)
	if err != nil {
		return false
	}
	h, err := os.Stat(home)
	if err != nil {
		return false
	}
	return os.SameFile(d, h)
}

// PublishProjectMarker creates the project marker in an opened project state
// directory. An existing regular marker is kept; any other existing entry is
// refused.
func PublishProjectMarker(state *os.Root) error {
	f, err := state.OpenFile(ProjectMarkerFileName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if errors.Is(err, os.ErrExist) {
		if info, statErr := state.Lstat(ProjectMarkerFileName); statErr == nil && info.Mode().IsRegular() {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("publish project marker: %w", err)
	}
	return f.Close()
}
