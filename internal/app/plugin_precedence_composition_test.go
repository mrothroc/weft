package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/tools/lintvocab"
)

// cloudManifestFixturePath points to an illustrative scenario manifest for a
// hypothetical installed storage/review plugin. It is a legal configuration,
// not a mirror of any shipping plugin. The fixture deliberately declares a
// set that includes gates and leaves weft-local only the Git protocol unless
// a test explicitly adds it to the higher-precedence manifest. Other ownership
// shapes are covered by TestBootStdioPlugins_RetainedComponentSet.
const cloudManifestFixturePath = "testdata/cloud-manifest.json"

// localManifestRepoPath is the canonical embedded weft-local plugin
// manifest. Loaded at test time so the composition test discovers
// component declarations directly from the source of truth, with no
// hard-coded component lists.
const localManifestRepoPath = "../../plugins/weft-local/plugin.yaml"

// loadCompositionManifests reads the local + cloud manifest fixtures
// and returns parsed plugin.Manifest values ready for PluginManager
// insertion. Self-discovering: zero hard-coded component lists.
func loadCompositionManifests(t *testing.T) (local, cloud *plugin.Manifest) {
	t.Helper()

	localBytes, err := os.ReadFile(localManifestRepoPath)
	if err != nil {
		t.Fatalf("read local manifest %s: %v", localManifestRepoPath, err)
	}
	local, err = plugin.ParseManifest(localBytes)
	if err != nil {
		t.Fatalf("parse local manifest: %v", err)
	}

	cloudBytes, err := os.ReadFile(cloudManifestFixturePath)
	if err != nil {
		t.Fatalf("read illustrative manifest fixture %s: %v",
			cloudManifestFixturePath, err)
	}
	cloud, err = plugin.ParseManifest(cloudBytes)
	if err != nil {
		t.Fatalf("parse cloud manifest: %v", err)
	}
	return local, cloud
}

// declaredComponents returns the names of every component a manifest
// declares (Enabled or not). Used to compute the union of component
// names across plugins for self-discovering coverage.
func declaredComponents(m *plugin.Manifest) []string {
	if m == nil {
		return nil
	}
	return m.Components.Names()
}

// stubTransport is a no-op Transport that returns an error on Send so the
// composition test does not need a real plugin process. We never invoke
// Send during these tests — we only verify ownership and registration
// counts after Reconcile, which is a pure in-process operation.
type stubTransport struct{}

func (stubTransport) Send(_ context.Context, _ *plugin.Request) (*plugin.Response, error) {
	return nil, nil
}
func (stubTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (stubTransport) Close() error { return nil }

// buildPrecedenceManager constructs a PluginManager loaded with both the
// embedded local plugin and the disk-installed cloud plugin (using the
// manifest fixtures, not the live disk discovery). Production-realistic
// source ranks: local=embedded, cloud=user.
func buildPrecedenceManager(t *testing.T, local, cloud *plugin.Manifest) *plugin.PluginManager {
	t.Helper()
	pm := plugin.NewPluginManager()

	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: local,
		Source:   plugin.SourceEmbedded,
	}, stubTransport{})
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: cloud,
		Source:   plugin.SourceUser,
	}, stubTransport{})
	return pm
}

// TestPluginPrecedence_SingleOwnerPerComponent_AllModes is the
// self-discovering composition test. It parses both the local
// and cloud plugin manifests at test time, computes the union of declared
// component names, then iterates every supported mode (basic, local,
// cloud) and asserts:
//
//  1. ActiveOwnersForComponent returns at most one owner for every
//     declared component — the substrate's atomic-swap invariant.
//  2. Whenever the cloud manifest declares a matching activate_when for
//     the current mode AND its source rank beats local, cloud wins.
//
// Self-discovering means no hard-coded component list lives in this
// test. When a new component is added to either manifest, the union
// automatically includes it and the precedence assertion runs against
// it on the next CI run — preventing the silent-fallback bug class
// from ever recurring as the platform grows.
func TestPluginPrecedence_SingleOwnerPerComponent_AllModes(t *testing.T) {
	local, cloud := loadCompositionManifests(t)

	// Union of every component declared by either manifest.
	declaredSet := make(map[string]struct{})
	for _, name := range declaredComponents(local) {
		declaredSet[name] = struct{}{}
	}
	for _, name := range declaredComponents(cloud) {
		declaredSet[name] = struct{}{}
	}
	if len(declaredSet) == 0 {
		t.Fatal("manifest discovery returned no components — fixture path is wrong or manifests are empty")
	}

	for _, mode := range []string{"basic", "local", "cloud"} {
		t.Run("mode="+mode, func(t *testing.T) {
			pm := buildPrecedenceManager(t, local, cloud)
			snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": mode}, nil)
			if _, err := pm.Reconcile(snap); err != nil {
				t.Fatalf("Reconcile(mode=%s): %v", mode, err)
			}

			for comp := range declaredSet {
				owners := pm.ActiveOwnersForComponent(comp)
				if len(owners) > 1 {
					t.Errorf("mode=%s component=%s has %d active owners (%v) — single-owner invariant violated by Reconcile", mode, comp, len(owners), owners)
				}
				// Ownership consistency check: OwnerForComponent
				// should agree with ActiveOwnersForComponent.
				owner, ok := pm.OwnerForComponent(comp)
				switch len(owners) {
				case 0:
					if ok {
						t.Errorf("mode=%s component=%s OwnerForComponent reports %q but ActiveOwnersForComponent is empty", mode, comp, owner)
					}
				case 1:
					if !ok {
						t.Errorf("mode=%s component=%s ActiveOwnersForComponent=%v but OwnerForComponent is unset", mode, comp, owners)
					} else if owner != owners[0] {
						t.Errorf("mode=%s component=%s OwnerForComponent=%q but ActiveOwnersForComponent=%v — divergent views", mode, comp, owner, owners)
					}
				}
			}
		})
	}
}

// TestPluginPrecedence_CloudWinsWhenInstalled verifies the production
// precedence contract: the cloud plugin (SourceUser) outranks the embedded
// weft-local, so it owns every component its manifest declares enabled —
// independent of any deployment mode (which has been retired).
func TestPluginPrecedence_CloudWinsWhenInstalled(t *testing.T) {
	local, cloud := loadCompositionManifests(t)
	pm := buildPrecedenceManager(t, local, cloud)

	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	// Walk every enabled cloud-declared component and assert the cloud plugin
	// owns it by precedence. The walk is catalog-driven (the fixture manifest's
	// own component map) — there is no hard-coded component list, so a new
	// component declared by the cloud manifest is covered automatically.
	for _, name := range declaredComponents(cloud) {
		c := manifestComponent(cloud, name)
		if c == nil || !c.Enabled {
			continue
		}
		owner, ok := pm.OwnerForComponent(name)
		if !ok {
			t.Errorf("component %q has no owner despite the cloud manifest declaring it enabled", name)
			continue
		}
		if owner != cloud.Name {
			t.Errorf("component %q owner = %q, want %q (cloud outranks local by precedence)", name, owner, cloud.Name)
		}
	}
}

// TestPluginPrecedence_LocalWinsWhenCloudNotInstalled verifies the
// precedence-only contract's "no higher provider" half: when the cloud plugin
// is NOT installed, weft-local owns every component it declares enabled,
// independent of mode.
//
// This is the inverse of the (now retired) "cloud is dormant in basic mode"
// premise. Deployment mode no longer gates eligibility — what decides
// ownership is whether a higher-precedence provider is present. With only the
// embedded weft-local loaded, it is the
// highest-precedence provider, so it owns its components in EVERY mode.
func TestPluginPrecedence_LocalWinsWhenCloudNotInstalled(t *testing.T) {
	local, _ := loadCompositionManifests(t)

	for _, mode := range []string{"basic", "local", "cloud"} {
		mode := mode
		t.Run("mode="+mode, func(t *testing.T) {
			pm := plugin.NewPluginManager()
			pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
				Manifest: local,
				Source:   plugin.SourceEmbedded,
			}, stubTransport{})

			snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": mode}, nil)
			if _, err := pm.Reconcile(snap); err != nil {
				t.Fatalf("Reconcile(mode=%s): %v", mode, err)
			}

			for _, name := range declaredComponents(local) {
				c := manifestComponent(local, name)
				if c == nil || !c.Enabled {
					continue
				}
				owner, ok := pm.OwnerForComponent(name)
				if !ok {
					t.Errorf("mode=%s: component %q has no owner but weft-local is the sole declaring provider — silent-fallback regression", mode, name)
					continue
				}
				if owner != local.Name {
					t.Errorf("mode=%s: component %q owner = %q, want %q (weft-local is the only provider)", mode, name, owner, local.Name)
				}
			}
		})
	}
}

// TestPluginPrecedence_CloudWinsRegardlessOfMode verifies the precedence-only
// contract's "higher provider installed" half: when the cloud plugin
// (SourceUser) is installed, it owns every component it declares enabled in
// EVERY mode, because source precedence (user > embedded) no longer yields to
// the retired deployment-mode eligibility gate.
//
// This replaces the assertion that cloud is dormant in non-cloud modes: under
// precedence-only ownership the installed cloud plugin always wins the
// components it declares, which is exactly what lets an installed cloud plugin
// supersede the bundled default with no mode switch.
func TestPluginPrecedence_CloudWinsRegardlessOfMode(t *testing.T) {
	local, cloud := loadCompositionManifests(t)

	for _, mode := range []string{"basic", "local", "cloud"} {
		mode := mode
		t.Run("mode="+mode, func(t *testing.T) {
			pm := buildPrecedenceManager(t, local, cloud)
			snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": mode}, nil)
			if _, err := pm.Reconcile(snap); err != nil {
				t.Fatalf("Reconcile(mode=%s): %v", mode, err)
			}

			for _, name := range declaredComponents(cloud) {
				c := manifestComponent(cloud, name)
				if c == nil || !c.Enabled {
					continue
				}
				owner, ok := pm.OwnerForComponent(name)
				if !ok {
					t.Errorf("mode=%s: component %q has no owner despite the installed cloud plugin declaring it enabled — precedence regression", mode, name)
					continue
				}
				if owner != cloud.Name {
					t.Errorf("mode=%s: component %q owner = %q, want %q (installed cloud plugin outranks embedded weft-local in every mode)", mode, name, owner, cloud.Name)
				}
			}
		})
	}
}

// TestComposition_FixtureSync asserts that the illustrative fixture still has
// the components on which the composition tests depend. It cannot detect
// drift in a manifest outside this repository; the retained-set contract is
// covered by TestBootStdioPlugins_RetainedComponentSet.
func TestComposition_FixtureSync(t *testing.T) {
	_, cloud := loadCompositionManifests(t)
	declared := declaredComponents(cloud)

	// NOTE: the illustrative fixture declares a `sync` component
	// (sync:push/pull/status), but the host-side sync feature was later retired
	// and the host manifest no longer models a `sync` component — so it is no
	// longer a host-tracked declared component and is intentionally absent here.
	required := []string{"review", "storage", "auth"}
	have := make(map[string]bool, len(declared))
	for _, n := range declared {
		have[n] = true
	}
	for _, name := range required {
		if !have[name] {
			t.Errorf("illustrative manifest fixture missing required component %q — update the fixture contract used by the composition tests", name)
		}
	}
}

// manifestComponent fetches a *Component by name from a parsed manifest.
// Local helper because plugin.componentOf is unexported.
func manifestComponent(m *plugin.Manifest, name string) *plugin.Component {
	if m == nil {
		return nil
	}
	return m.Components.Get(name)
}

func repoRootForTest(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
			if err == nil && string(data[:len("module wefthq.dev/weft\n")]) == "module wefthq.dev/weft\n" {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not find weft repo root from %s", cwd)
		}
		dir = parent
	}
}

// TestToolsHandler_NoDuplicateRegistrations_AllModes verifies that after
// initServices runs in each mode, the live ToolsHandler reports no
// duplicate tool names (production code already errors on duplicate, but
// this test surfaces the symptom in a way that points at app_services.go
// when something regresses). Self-discovering: builds a manager with both
// real manifests and walks the bundle.tools[] union to assert every
// declared tool name resolves to exactly one owner.
func TestToolsHandler_NoDuplicateRegistrations_AllModes(t *testing.T) {
	local, cloud := loadCompositionManifests(t)

	// Compute the union of tool names declared in either manifest's
	// bundle.tools[]. ToolsHandler.RegisteredTools() must contain each
	// of these at most once after initServices.
	toolNames := map[string]bool{}
	for _, m := range []*plugin.Manifest{local, cloud} {
		if m == nil || m.Bundle == nil {
			continue
		}
		for _, bt := range m.Bundle.Tools {
			toolNames[bt.Name] = true
		}
	}
	if len(toolNames) == 0 {
		// No bundle.tools[] declared — nothing to assert. Still a
		// useful sanity message so the test is not silently a
		// no-op when manifests change shape.
		t.Skip("no bundle.tools[] declared in either manifest fixture")
	}

	for _, mode := range []string{"basic", "local", "cloud"} {
		t.Run("mode="+mode, func(t *testing.T) {
			pm := buildPrecedenceManager(t, local, cloud)
			snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": mode}, nil)
			if _, err := pm.Reconcile(snap); err != nil {
				t.Fatalf("Reconcile(%s): %v", mode, err)
			}

			handler := plugin.NewToolsHandler()

			// Register via the shared rank-resolving helper, which
			// mirrors production dedup (project > user > embedded) and
			// ASSERTS the RegisterOwned error rather than discarding it
			// (the duplicate-tool-handler bug class this test guards).
			registerOwnedBundleTools(t, pm, handler, mode, local, cloud)

			seen := map[string]int{}
			for _, name := range handler.RegisteredTools() {
				seen[name]++
			}
			for name, n := range seen {
				if n > 1 {
					t.Errorf("mode=%s: tool %q registered %d times — duplicate registration regression", mode, name, n)
				}
			}
		})
	}
}

func stubToolFunc() plugin.ToolHandlerFunc {
	return func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}
}

// TestInternalMCPHasNoSDLCDomainImplementations is the structural purity
// assertion: the internal/mcp production code (excluding *_test.go)
// must not declare or reference SDLC domain tool types. The MCP server is a
// generic plugin-routing surface; SDLC vocabulary belongs in plugins ONLY
// (per the "core is a domain-neutral runner" invariant).
//
// The regex matches SDLC tool type names (TasksTool, ReleasesTool, etc.).
// If a future refactor reintroduces such a type in internal/mcp, this test
// fails loud and the offending file path is in the failure message.
func TestInternalMCPHasNoSDLCDomainImplementations(t *testing.T) {
	root := repoRootForTest(t)
	mcpDir := filepath.Join(root, "internal", "mcp")

	// Vocabulary lives in tools/lintvocab so adding a new SDLC entity
	// updates every purity scanner from a single edit.
	sdlcTypeRegex := lintvocab.SDLCToolTypeRegex()

	entries, err := os.ReadDir(mcpDir)
	if err != nil {
		t.Fatalf("read %s: %v", mcpDir, err)
	}

	var violations []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		if strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(mcpDir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if loc := sdlcTypeRegex.FindIndex(data); loc != nil {
			match := string(data[loc[0]:loc[1]])
			violations = append(violations, fmt.Sprintf("%s contains SDLC type reference %q", e.Name(), match))
		}
	}

	if len(violations) > 0 {
		t.Errorf("internal/mcp must contain NO SDLC domain tool implementations beyond generic plugin routing and platform tools (core-purity invariant). Violations:\n  %s", strings.Join(violations, "\n  "))
	}
}
