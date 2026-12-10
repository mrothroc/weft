package install

import (
	"fmt"
	"path/filepath"
)

// skillDirInstaller is the shared implementation for asset-only clients: the
// ones that discover Agent Skills from a directory and have NO MCP config
// surface. It implements AssetCapableInstaller but deliberately NOT
// MCPRegistrationInstaller, so the CLI skips these clients for the MCP-entry
// path by compile-time type assertion rather than via a faked unsupported
// error.
//
// gemini, opencode and pi differ from each other only in the four directories
// below. They previously existed as three structurally identical types; the
// pi client made that a three-way copy and the duplication was collapsed
// here instead. A new asset-only client should be a constructor, not a
// fourth copy — and if one ever needs different PlanAssets behaviour, give
// THAT client its own type rather than adding a branch here.
type skillDirInstaller struct {
	// name is the canonical client name (the value passed to --client).
	name string

	// userSkills / userIndexDir are resolved relative to the user's home
	// directory; projectSkills / projectIndexDir relative to the project
	// root. Each is a path segment list joined by the accessors below.
	userSkills      []string
	userIndexDir    []string
	projectSkills   []string
	projectIndexDir []string
}

// newGeminiInstaller returns the gemini asset-only client.
func newGeminiInstaller() *skillDirInstaller {
	return &skillDirInstaller{
		name:            "gemini",
		userSkills:      []string{".gemini", "skills"},
		userIndexDir:    []string{".gemini"},
		projectSkills:   []string{".gemini", "skills"},
		projectIndexDir: []string{".gemini"},
	}
}

// newOpenCodeInstaller returns the opencode asset-only client. Note the
// asymmetry: opencode's global config lives under ~/.config/opencode while
// its project config is <root>/.opencode.
func newOpenCodeInstaller() *skillDirInstaller {
	return &skillDirInstaller{
		name:            "opencode",
		userSkills:      []string{".config", "opencode", "skills"},
		userIndexDir:    []string{".config", "opencode"},
		projectSkills:   []string{".opencode", "skills"},
		projectIndexDir: []string{".opencode"},
	}
}

// newPiInstaller returns the pi asset-only client. pi ships no MCP surface —
// its own documentation states it "intentionally does not include built-in
// MCP" — so asset sync is the whole integration.
//
// The directories are pi's documented skill-discovery roots (pi
// docs/skills.md § Locations): `~/.pi/agent/skills/` global and
// `.pi/skills/` project. pi ALSO reads `~/.agents/skills/` and
// `.agents/skills/`, but those are the cross-harness shared roots — writing
// weft-managed assets there would install them into every agent honouring
// the convention, which is a different decision from "install for pi".
func newPiInstaller() *skillDirInstaller {
	return &skillDirInstaller{
		name:            "pi",
		userSkills:      []string{".pi", "agent", "skills"},
		userIndexDir:    []string{".pi", "agent"},
		projectSkills:   []string{".pi", "skills"},
		projectIndexDir: []string{".pi"},
	}
}

func (s *skillDirInstaller) Name() string { return s.name }

// resolve joins the user- or project-scoped segments for the given scope,
// appending trailing leaf segments (e.g. the managed-index filename).
func (s *skillDirInstaller) resolve(ctx AssetContext, user, project []string, leaf ...string) (string, error) {
	switch ctx.Scope {
	case ScopeUser:
		return userHomeJoin(append(append([]string{}, user...), leaf...)...)
	case ScopeProject:
		if ctx.ProjectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		parts := append([]string{ctx.ProjectRoot}, project...)
		return filepath.Join(append(parts, leaf...)...), nil
	default:
		return "", fmt.Errorf("unknown scope %q", ctx.Scope)
	}
}

func (s *skillDirInstaller) skillsRoot(ctx AssetContext) (string, error) {
	return s.resolve(ctx, s.userSkills, s.projectSkills)
}

func (s *skillDirInstaller) ManagedIndexPath(ctx AssetContext) (string, error) {
	return s.resolve(ctx, s.userIndexDir, s.projectIndexDir, managedIndexFilename)
}

func (s *skillDirInstaller) PlanAssets(ctx AssetContext, readSourceFile func(plugin, path string) ([]byte, error)) (*AssetPlan, error) {
	skillsRoot, err := s.skillsRoot(ctx)
	if err != nil {
		return nil, err
	}
	indexPath, err := s.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	return planAgentSkillDirectoryAssets(s.Name(), ctx, indexPath, skillsRoot, readSourceFile)
}

func (s *skillDirInstaller) ApplyAssets(plan *AssetPlan) error {
	return applyManagedAssetPlan(plan)
}

func (s *skillDirInstaller) PlanUninstall(ctx AssetContext) (*AssetPlan, error) {
	indexPath, err := s.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	return planAgentSkillDirectoryUninstall(s.Name(), ctx, indexPath)
}
