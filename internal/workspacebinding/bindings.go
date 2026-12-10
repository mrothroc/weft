// Package workspacebinding owns neutral directory-to-workspace names.
package workspacebinding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Binding maps a directory path to a workspace name.
type Binding struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	GitCommonDir string `json:"git_common_dir,omitempty"`
}

// Bindings is the on-disk format for ~/.weft/workspace-bindings.json.
type Bindings struct {
	Bindings []Binding `json:"bindings"`
}

const bindingsFileName = "workspace-bindings.json"

// FilePath returns the path to ~/.weft/workspace-bindings.json.
func FilePath(supplied ...runtimepath.Inputs) (string, error) {
	var home string
	var err error
	if len(supplied) > 0 {
		home, err = supplied[0].Home, supplied[0].HomeErr
	} else {
		home, err = os.UserHomeDir()
	}
	if err != nil {
		return "", fmt.Errorf("getting home directory: %w", err)
	}
	return filepath.Join(home, ".weft", bindingsFileName), nil
}

// Load reads the workspace bindings file.
// Returns an empty bindings struct if the file does not exist.
func Load(supplied ...runtimepath.Inputs) (*Bindings, error) {
	path, err := FilePath(supplied...)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Bindings{}, nil
		}
		return nil, fmt.Errorf("reading bindings file: %w", err)
	}

	var bindings Bindings
	if err := json.Unmarshal(data, &bindings); err != nil {
		return nil, fmt.Errorf("parsing bindings file: %w", err)
	}
	return &bindings, nil
}

// Save writes the workspace bindings file atomically.
func Save(bindings *Bindings, supplied ...runtimepath.Inputs) error {
	if bindings != nil {
		for _, binding := range bindings.Bindings {
			if strings.TrimSpace(binding.Name) == "" {
				return fmt.Errorf("workspace name must not be blank")
			}
			if !filepath.IsAbs(binding.Path) {
				return fmt.Errorf("workspace binding path must be absolute")
			}
			if binding.GitCommonDir != "" && !filepath.IsAbs(binding.GitCommonDir) {
				return fmt.Errorf("workspace binding git common directory must be absolute")
			}
		}
	}
	path, err := FilePath(supplied...)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating bindings directory: %w", err)
	}

	data, err := json.MarshalIndent(bindings, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding bindings: %w", err)
	}
	data = append(data, '\n')

	// 0o600: workspace-bindings.json is user-specific ~/.weft config (directory
	// created 0o700 above) and holds no group/world-readable data, so restrict it
	// to the owner — matching the sibling ~/.weft credential/pin writers
	// (internal/worker credential_source_file.go, daemon_worker_pin.go).
	return writeFileAtomic(path, data, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".workspace-bindings-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp bindings file: %w", err)
	}
	tmpName := tmp.Name()
	keepTemp := true
	defer func() {
		if keepTemp {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing temp bindings file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp bindings file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temp bindings file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("renaming temp bindings file: %w", err)
	}
	keepTemp = false
	return nil
}

// DirectoryIdentity uses the common Git directory for all checkouts of a
// repository. A malformed .git marker is an error, not a non-Git fallback.
func DirectoryIdentity(dir string) (path, identity string, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("resolving workspace identity for directory %q: %w; repair Git metadata or directory permissions; for dubious ownership, verify the owner and configure git safe.directory only for a trusted repository", dir, err)
		}
	}()
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", "", err
	}
	gitRoot := ""
	for current := canonical; ; current = filepath.Dir(current) {
		if _, err := os.Stat(filepath.Join(current, ".git")); err == nil {
			gitRoot = current
			break
		} else if !os.IsNotExist(err) {
			return "", "", err
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	if gitRoot == "" {
		return canonical, "", nil
	}
	out, err := gitCommonDirectory(canonical)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if diagnostic := strings.TrimSpace(string(exitErr.Stderr)); diagnostic != "" {
				return "", "", fmt.Errorf("resolving repository identity: %w: %s", err, diagnostic)
			}
		}
		return "", "", fmt.Errorf("resolving repository identity: %w", err)
	}
	common := strings.TrimSpace(string(out))
	if !filepath.IsAbs(common) {
		return "", "", fmt.Errorf("git common directory is not absolute")
	}
	common, err = filepath.EvalSymlinks(common)
	if err != nil {
		return "", "", err
	}
	return canonical, common, nil
}

// gitCommonDirectory is a seam for counting actual identity subprocesses.
var gitCommonDirectory = func(path string) ([]byte, error) {
	cmd := exec.Command("git", "-C", path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err := gitcompat.CheckCommand(context.Background(), cmd); err != nil {
		return nil, err
	}
	return cmd.Output()
}

var legacyIdentities = struct {
	sync.Mutex
	records map[Binding]bindingIdentity
}{records: make(map[Binding]bindingIdentity)}

type bindingIdentity struct {
	path, common string
	err          error
}

// BindingIdentity caches legacy identity and metadata errors for this process.
// Git requirements stay in gitcompat's executable-identity cache so replacing
// an unsupported Git can repair a refused legacy binding without a restart.
func BindingIdentity(b Binding) (string, string, error) {
	if b.GitCommonDir != "" {
		common, err := filepath.EvalSymlinks(b.GitCommonDir)
		return filepath.Clean(b.Path), common, err
	}
	legacyIdentities.Lock()
	defer legacyIdentities.Unlock()
	if cached, ok := legacyIdentities.records[b]; ok {
		return cached.path, cached.common, cached.err
	}
	path, common, err := DirectoryIdentity(b.Path)
	var requirement *gitcompat.RequirementError
	if !errors.As(err, &requirement) {
		legacyIdentities.records[b] = bindingIdentity{path, common, err}
	}
	return path, common, err
}

func containsDirectory(parent, child string) bool {
	if !filepath.IsAbs(parent) {
		return false
	}
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func canonicalStoredPath(path string) string {
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		return canonical
	}
	return filepath.Clean(path)
}

func skipRecord(b Binding) {
	slog.Warn("skipping invalid or unresolvable workspace binding", "path", b.Path, "name", b.Name)
}

func recordCandidate(b Binding, path, common string) bool {
	return containsDirectory(canonicalStoredPath(b.Path), path) ||
		(common != "" && b.GitCommonDir != "" && canonicalStoredPath(b.GitCommonDir) == common)
}

// ResolveBinding tries stored path and common directory before probing legacy
// records. Skipping a possible match must never fall back to another workspace.
func ResolveBinding(dir string, bindings []Binding) (Binding, bool, error) {
	path, common, err := DirectoryIdentity(dir)
	if err != nil {
		return Binding{}, false, err
	}
	type candidate struct {
		binding      Binding
		path, common string
	}
	valid := make([]candidate, 0, len(bindings))
	blocked, uncertain := false, false
	for _, b := range bindings {
		if strings.TrimSpace(b.Name) == "" || !filepath.IsAbs(b.Path) || (b.GitCommonDir != "" && !filepath.IsAbs(b.GitCommonDir)) {
			skipRecord(b)
			blocked = blocked || recordCandidate(b, path, common)
			uncertain = uncertain || (common != "" && b.GitCommonDir == "")
			continue
		}
		boundPath, pathErr := filepath.EvalSymlinks(b.Path)
		boundCommon := ""
		if b.GitCommonDir != "" {
			boundCommon, err = filepath.EvalSymlinks(b.GitCommonDir)
			// Stored repository identity survives removal of the original checkout.
			if pathErr != nil {
				boundPath = filepath.Clean(b.Path)
			}
		} else {
			err = pathErr
		}
		if err != nil {
			skipRecord(b)
			blocked = blocked || recordCandidate(b, path, common)
			uncertain = uncertain || common != ""
			continue
		}
		valid = append(valid, candidate{b, boundPath, boundCommon})
	}
	if blocked {
		return Binding{}, false, nil
	}
	// Search both cheap tiers before any legacy Git subprocess.
	for _, exactPath := range []bool{true, false} {
		var match Binding
		found := false
		for _, c := range valid {
			matches := common != "" && common == c.common
			if exactPath {
				matches = path == c.path
			}
			if !matches {
				continue
			}
			if found && match.Name != c.binding.Name {
				return Binding{}, false, fmt.Errorf("ambiguous workspace binding for repository")
			}
			match, found = c.binding, true
		}
		if found {
			return match, true, nil
		}
	}
	var repoMatch, ancestor Binding
	found, depth := false, 0
	ambiguousAncestor := false
	for _, c := range valid {
		if c.binding.GitCommonDir != "" {
			continue
		}
		boundPath, boundCommon, err := BindingIdentity(c.binding)
		if err != nil {
			var requirement *gitcompat.RequirementError
			if errors.As(err, &requirement) {
				return Binding{}, false, err
			}
			skipRecord(c.binding)
			if recordCandidate(c.binding, path, common) {
				blocked = true
			}
			uncertain = uncertain || common != ""
			continue
		}
		if common != "" && common == boundCommon {
			if found && repoMatch.Name != c.binding.Name {
				return Binding{}, false, fmt.Errorf("ambiguous workspace binding for repository")
			}
			repoMatch, found = c.binding, true
		}
		if boundCommon == "" && containsDirectory(boundPath, path) {
			if len(boundPath) > depth {
				ancestor, depth = c.binding, len(boundPath)
				ambiguousAncestor = false
			} else if len(boundPath) == depth && ancestor.Name != c.binding.Name {
				ambiguousAncestor = true
			}
		}
	}
	if blocked {
		return Binding{}, false, nil
	}
	if found {
		return repoMatch, true, nil
	}
	if uncertain {
		return Binding{}, false, nil
	}
	if ambiguousAncestor {
		return Binding{}, false, fmt.Errorf("ambiguous workspace binding for repository")
	}
	return ancestor, depth > 0, nil
}

// Resolve reads host binding state once. Empty directory means unbound.
func Resolve(directory string) (string, error) {
	if directory == "" {
		return "", nil
	}
	file, err := Load()
	if err != nil {
		return "", err
	}
	if len(file.Bindings) == 0 {
		return "", nil
	}
	binding, found, err := ResolveBinding(directory, file.Bindings)
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	return binding.Name, nil
}
