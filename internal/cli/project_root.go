package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const projectMarker = storepaths.ProjectMarkerFileName

const (
	homeProjectGuidance       = "If HOME intentionally serves as your project, run `weft init` there once. Existing configuration and data are preserved."
	unresolvedHomeGuidance    = "HOME could not be resolved. To select a project, set HOME or mark the project with `.weft/project-root`."
	pluginProjectGuidance     = "Run `weft init` in the directory that owns the project-local plugins before using its commands or starting MCP there."
	credentialProjectGuidance = "Run `weft init` in the directory that owns the project-local claim or credential provider, or configure an eligible user-installed provider for account-level use."
)

type projectLocation struct {
	root               string
	empty              os.FileInfo
	guidance           string
	rejectedPluginRoot string
}

// The serial Cobra invocation binds one location before startup effects.
var activeProjectLocation *projectLocation

func locateProject(inputs runtimepath.ProcessInputs) projectLocation {
	if inputs.WorkingDirErr != nil {
		return projectLocation{}
	}
	dir, err := filepath.EvalSymlinks(inputs.WorkingDir)
	if err != nil || !filepath.IsAbs(dir) {
		return projectLocation{}
	}
	var home os.FileInfo
	if inputs.Paths.HomeErr == nil {
		home, _ = os.Stat(inputs.Paths.Home)
	}
	var rejected projectLocation
	for {
		if filepath.Base(dir) != storepaths.DirName {
			location := projectCandidate(dir, home)
			if location.root != "" {
				return location
			}
			if rejected.guidance == "" && location.guidance != "" {
				rejected = location
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return rejected
		}
		dir = parent
	}
}

func projectCandidate(dir string, home os.FileInfo) projectLocation {
	if git, err := os.Stat(filepath.Join(dir, ".git")); err == nil && (git.IsDir() || git.Mode().IsRegular()) {
		return projectLocation{root: dir}
	}
	state := filepath.Join(dir, storepaths.DirName)
	info, err := os.Lstat(state)
	hasState := err == nil && info.IsDir()
	if hasState && regularProjectEntry(state, projectMarker) {
		return projectLocation{root: dir}
	}
	if home == nil {
		return projectLocation{guidance: unresolvedHomeGuidance}
	}
	if !hasState {
		return projectLocation{}
	}
	root, err := os.Stat(dir)
	if err != nil {
		return projectLocation{}
	}
	if os.SameFile(root, home) {
		return projectLocation{guidance: homeProjectGuidance}
	}
	for _, name := range []string{"cache", "runtime", "workers", "workspace-bindings.json", "adhoc-authorities"} {
		if _, err := os.Lstat(filepath.Join(state, name)); !errors.Is(err, os.ErrNotExist) {
			return projectLocation{}
		}
	}

	entries, err := os.ReadDir(state)
	if err != nil {
		return projectLocation{}
	}
	if len(entries) == 0 {
		return projectLocation{root: dir, empty: info}
	}
	workflows, _ := os.Lstat(filepath.Join(state, "workflows"))
	if regularProjectEntry(state, "process.yaml") ||
		(regularProjectEntry(state, "config.json") && workflows != nil && workflows.IsDir()) ||
		legacyProjectAuth(state) {
		return projectLocation{root: dir}
	}
	if plugins, err := os.Lstat(filepath.Join(state, "plugins")); err == nil && plugins.IsDir() {
		return projectLocation{guidance: pluginProjectGuidance, rejectedPluginRoot: dir}
	}
	return projectLocation{}
}

// These declarations can explain a refusal, but are never loaded as providers.
func (location projectLocation) rejectedPlugins() []plugin.DiscoveredPlugin {
	if location.rejectedPluginRoot == "" {
		return nil
	}
	discovered, _ := plugin.Discover(location.rejectedPluginRoot)
	var rejected []plugin.DiscoveredPlugin
	for _, dp := range discovered {
		if dp.Source == plugin.SourceProject {
			rejected = append(rejected, dp)
		}
	}
	return rejected
}

func declaresExecutionCredentials(manifest *plugin.Manifest) bool {
	storage := manifest.Components.Get("storage")
	return storage != nil && storage.Enabled && hasExecutionCredentialCapability(storage.Capabilities)
}

func hasExecutionCredentialCapability(capabilities []plugin.CapabilityDecl) bool {
	for _, decl := range capabilities {
		if decl.Name == coreplugin.ExecutionCredentialCapability {
			return true
		}
	}
	return false
}

type rejectedProjectTool struct {
	definition gomcp.Tool
	refusal    *plugin.ProtocolError
}

func (location projectLocation) rejectedTools() []rejectedProjectTool {
	if location.rejectedPluginRoot == "" {
		return nil
	}
	inventory, ownership, err := plugin.DiscoverPublicationInventory(location.rejectedPluginRoot, nil)
	if err != nil {
		inventory = location.rejectedPlugins()
	}
	var tools []rejectedProjectTool
	for _, dp := range inventory {
		if dp.Source != plugin.SourceProject || dp.Manifest.Bundle == nil || !plugin.AdmitBundlePublication(dp.Manifest, ownership) {
			continue
		}
		guidance := location.guidance
		if declaresExecutionCredentials(dp.Manifest) {
			guidance = credentialProjectGuidance
		}
		for _, decl := range dp.Manifest.Bundle.Tools {
			tools = append(tools, rejectedProjectTool{gomcp.Tool{
				Name: decl.Name, Description: decl.Description,
				RawInputSchema: []byte(`{"type":"object","additionalProperties":true}`),
			}, location.storeRefusal(guidance)})
		}
	}
	return tools
}

func regularProjectEntry(dir, name string) bool {
	info, err := os.Lstat(filepath.Join(dir, name))
	return err == nil && info.Mode().IsRegular()
}

func legacyProjectAuth(state string) bool {
	return regularProjectEntry(state, "auth.json") &&
		(regularProjectEntry(state, storepaths.QuestDBFileName) ||
			regularProjectEntry(state, "weft.db") ||
			regularProjectEntry(state, storepaths.ProjectDBFileName))
}

func projectFor(inputs runtimepath.ProcessInputs) projectLocation {
	if activeProjectLocation != nil {
		return *activeProjectLocation
	}
	return locateProject(inputs)
}

// hasLiveCatalogProject checks the project prerequisite shared by live catalog
// registration and the core declarations rendered in help.
func hasLiveCatalogProject(root string) bool {
	if root == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(root, storepaths.DirName))
	return err == nil && info.IsDir()
}

// boundProject returns the project the composition root bound for this
// invocation. An unbound caller gets no project, never a fresh process
// snapshot, so it refuses instead of resolving from different inputs.
func boundProject() projectLocation {
	if activeProjectLocation != nil {
		return *activeProjectLocation
	}
	return projectLocation{}
}

func requireProjectRoot(root string) error {
	location := boundProject()
	location.root = root
	_, err := location.requireRoot()
	return err
}

func (location projectLocation) requireRoot() (string, error) {
	if location.root == "" {
		return "", projectNavigation(location.storeRefusal(""))
	}
	return location.root, nil
}

func (location projectLocation) storeRefusal(guidance string) *plugin.ProtocolError {
	if guidance == "" {
		guidance = location.guidance
	}
	return mcp.NoProjectStoreError(isLegacyHomeStore(os.Getenv("WEFT_DB")), guidance)
}

func projectNavigation(refusal *plugin.ProtocolError) error {
	return &NavigationalError{Err: refusal, Suggestion: refusal.Details["next_action"].(string)}
}

// A formerly empty project remains discoverable after its first write.
func (location projectLocation) prepareWrite() error {
	if location.empty == nil {
		return nil
	}
	root, err := os.OpenRoot(filepath.Join(location.root, storepaths.DirName))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(location.empty, info) {
		return fmt.Errorf("project state directory changed since selection")
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		if marker, err := root.Lstat(projectMarker); err == nil && marker.Mode().IsRegular() {
			return nil
		}
		return fmt.Errorf("project state directory is no longer empty")
	}
	return storepaths.PublishProjectMarker(root)
}
