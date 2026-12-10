package gates

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ResolutionStatus records whether the operator's cwd was confidently tied
// to the repository named by the release. ResolutionUnset is intentionally the
// zero value so missing evidence can never silently pass the deploy gate.
type ResolutionStatus int

const (
	ResolutionUnset ResolutionStatus = iota
	ResolutionResolved
	ResolutionNoRepoLabel
	ResolutionNoCwd
	ResolutionCwdNotAWorktree
	ResolutionCwdRepoMismatch
	ResolutionReleaseUnavailable
)

// Resolution is the fail-closed result of resolving release labels and cwd to
// exactly one target worktree.
type Resolution struct {
	Roots       []string
	TargetRepo  string
	Status      ResolutionStatus
	CwdRepoBase string
}

// ResolveTargetRepo resolves the release's nonblank repo:<name> label against
// the basename of the git worktree containing cwd. A scope: label names a work
// area (scope:core, scope:backlog), never a repository, so a release without
// repo: resolves to ResolutionNoRepoLabel whatever its scope: says.
func ResolveTargetRepo(labels []string, cwd string) (Resolution, error) {
	targetRepo := targetRepoFromLabels(labels)
	if targetRepo == "" {
		return Resolution{Status: ResolutionNoRepoLabel}, nil
	}

	resolution := Resolution{TargetRepo: targetRepo}
	if strings.TrimSpace(cwd) == "" {
		resolution.Status = ResolutionNoCwd
		return resolution, nil
	}

	root, err := findGitRoot(cwd)
	if err != nil {
		return resolution, err
	}
	if root == "" {
		resolution.Status = ResolutionCwdNotAWorktree
		return resolution, nil
	}

	resolution.CwdRepoBase = filepath.Base(root)
	if resolution.CwdRepoBase != targetRepo {
		resolution.Status = ResolutionCwdRepoMismatch
		return resolution, nil
	}

	resolution.Roots = []string{root}
	resolution.Status = ResolutionResolved
	return resolution, nil
}

func targetRepoFromLabels(labels []string) string {
	for _, label := range labels {
		if value, ok := labelValue(label, "repo:"); ok {
			return value
		}
	}
	return ""
}

// ReleaseCodeReviewTargetRefusal is TargetResolutionRefusal for release code
// review, whose target is resolved from the review root, not the cwd.
func ReleaseCodeReviewTargetRefusal(releaseID string, resolution Resolution) string {
	action := fmt.Sprintf("`weft code review --release-id %s --root <checkout>`", releaseID)
	return TargetResolutionRefusal(releaseID, action, "review root", resolution)
}

// TargetResolutionRefusal is the one operator-facing explanation of an
// unresolved target, shared by the deploy gate and release code review so each
// refusal names the same remedy. action is the command to rerun and location
// names what was resolved (the operator cwd, a review root).
func TargetResolutionRefusal(releaseID, action, location string, resolution Resolution) string {
	required := resolution.TargetRepo
	if required == "" {
		required = "<name>"
	}
	switch resolution.Status {
	case ResolutionNoRepoLabel:
		return fmt.Sprintf(
			"release %s has no target repository label; a `scope:` label names a work area and is not read as a repository, so add a `repo:<name>` label to the release, then run %s from a checkout directory named %s",
			releaseID, action, required)
	case ResolutionNoCwd:
		return fmt.Sprintf(
			"release %s targets repository %s, but the %s is unavailable; run %s from a checkout directory named %s",
			releaseID, required, location, action, required)
	case ResolutionCwdNotAWorktree:
		return fmt.Sprintf(
			"release %s targets repository %s, but the %s is not inside a git worktree; run %s from a checkout directory named %s",
			releaseID, required, location, action, required)
	case ResolutionCwdRepoMismatch:
		found := resolution.CwdRepoBase
		if found == "" {
			found = "<unknown>"
		}
		return fmt.Sprintf(
			"release %s targets repository %s, but the %s resolves to checkout directory %s; run %s from a checkout directory named %s",
			releaseID, required, location, found, action, required)
	case ResolutionReleaseUnavailable:
		return fmt.Sprintf(
			"release %s could not be loaded, so its target repository labels are unavailable; resolve the release lookup error, ensure it has a `repo:<name>` label, then run %s from a checkout directory named %s",
			releaseID, action, required)
	case ResolutionResolved:
		return fmt.Sprintf(
			"release %s target repository resolution did not produce exactly one worktree; run %s from a checkout directory named %s",
			releaseID, action, required)
	default:
		return fmt.Sprintf(
			"release %s target repository resolution is unavailable; ensure the release has a `repo:<name>` label, then run %s from a checkout directory named %s",
			releaseID, action, required)
	}
}

func labelValue(label, prefix string) (string, bool) {
	if !strings.HasPrefix(label, prefix) {
		return "", false
	}
	value := strings.TrimSpace(strings.TrimPrefix(label, prefix))
	return value, value != ""
}

func findGitRoot(cwd string) (string, error) {
	current, err := filepath.Abs(cwd)
	if err != nil {
		return "", fmt.Errorf("resolve cwd %q: %w", cwd, err)
	}
	current = filepath.Clean(current)

	for {
		info, err := os.Stat(current)
		if err != nil {
			return "", fmt.Errorf("inspect cwd ancestor %q: %w", current, err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("inspect cwd ancestor %q: not a directory", current)
		}

		gitEntry := filepath.Join(current, ".git")
		gitInfo, err := os.Stat(gitEntry)
		switch {
		case err == nil && (gitInfo.IsDir() || gitInfo.Mode().IsRegular()):
			return current, nil
		case err == nil:
			return "", fmt.Errorf("inspect git entry %q: not a file or directory", gitEntry)
		case errors.Is(err, os.ErrNotExist):
			// Keep walking toward the filesystem root.
		default:
			return "", fmt.Errorf("inspect git entry %q: %w", gitEntry, err)
		}

		parent := filepath.Dir(current)
		if parent == current {
			return "", nil
		}
		current = parent
	}
}
