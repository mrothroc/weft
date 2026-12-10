package install

import (
	"fmt"
	"os"
	"path/filepath"
)

// claude-code asset adapter.
//
// claude-code consumes skills from `<root>/.claude/skills/<stem>/SKILL.md`
// and slash commands from `<root>/.claude/commands/<stem>.md`. Both
// formats are markdown with YAML frontmatter. Skills are rendered in
// the Agent Skills open-standard directory layout with normalized
// `name` + single-line `description` frontmatter; slash commands keep
// their Claude-specific flat-file layout and pass-through frontmatter.
//
// The managed-asset index lives at `<root>/.claude/.weft-managed-index.json`
// — co-located with the assets it manages so an operator inspecting the
// directory sees both at once.

// claudeCodeAssetRoot returns the absolute `<root>/.claude` directory
// that owns this adapter's assets, given the requested scope. Both
// scopes are supported (claude-code has user and project layouts).
func (c *claudeCodeInstaller) assetRoot(ctx AssetContext) (string, error) {
	switch ctx.Scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".claude"), nil
	case ScopeProject:
		if ctx.ProjectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		return filepath.Join(ctx.ProjectRoot, ".claude"), nil
	default:
		return "", fmt.Errorf("unknown scope %q", ctx.Scope)
	}
}

// ManagedIndexPath returns the managed-index path for the (scope, root) pair.
func (c *claudeCodeInstaller) ManagedIndexPath(ctx AssetContext) (string, error) {
	root, err := c.assetRoot(ctx)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, managedIndexFilename), nil
}
