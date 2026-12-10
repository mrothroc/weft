package app

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/mcp/docs"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
)

// registerBundleDocs performs the one-shot CLI registration using the same
// declaration reader as the live MCP refresh. Failed initial reads are omitted.
func registerBundleDocs(bundle *plugin.Bundle, pluginName string, readFile func(string) ([]byte, error), sources ...docs.SourceInfo) []mcp.PluginDoc {
	source := docs.SourceInfo{Tier: "legacy"}
	if len(sources) > 0 {
		source = sources[0]
	}
	topics, failures := readDocDeclarations(bundle, pluginName, source, readFile)
	if failures != "" {
		slog.Warn("failed to load plugin docs", "plugin", pluginName, "error", failures)
	}
	var out []mcp.PluginDoc
	for _, t := range topics {
		if !t.HasSnapshot {
			continue
		}
		docs.RegisterPluginTopicWithSource(pluginName, t.Topic.Name, t.Topic.Description, t.Content, t.Path, t.ReadFile, t.Source)
		out = append(out, mcp.PluginDoc{PluginName: pluginName, Topic: t.Topic.Name, Description: t.Topic.Description, Content: t.Content, Path: t.Path, ReadFile: t.ReadFile, Source: t.Source})
	}
	return out
}

var cliDocPublication struct {
	sync.Mutex
	scopes map[docs.PluginDocScope]bool
}

// RegisterDiscoveredPluginDocs publishes the CLI's read-only discovery view.
// Discovery is read-only: it never materializes the bundled-binary cache, so
// `weft docs` and the docs-only MCP server create no runtime or cache state.
// The bundled tier is still reported with its bundled source, rank and version
// directory, reading its served bytes from the embedded staged tree, so
// provenance matches the materializing path.
func RegisterDiscoveredPluginDocs(projectRoot string) error {
	cliDocPublication.Lock()
	defer cliDocPublication.Unlock()
	discovered, owners, discoveryErr := plugin.DiscoverPublicationInventory(projectRoot, nil)
	if discoveryErr != nil {
		// Unmarked sources can still serve from ordinary discovery. Missing
		// ownership evidence rules out every opted-in source.
		var err error
		discovered, err = plugin.DiscoverAllIncludingDisabledReadOnly(projectRoot)
		if err != nil {
			discovered = nil
		}
	}
	scopes := make(map[docs.PluginDocScope]bool)
	for _, dp := range discovered {
		if dp.Manifest == nil || dp.Manifest.Bundle == nil {
			continue
		}
		scope := docScope(dp)
		if !plugin.AdmitBundlePublication(dp.Manifest, owners) {
			docs.ReplacePluginTopicSet(scope, nil)
			continue
		}
		registerBundleDocs(dp.Manifest.Bundle, dp.Manifest.Name, dp.ReadFile, docSource(dp))
		scopes[scope] = true
	}
	for scope := range cliDocPublication.scopes {
		if !scopes[scope] {
			docs.ReplacePluginTopicSet(scope, nil)
		}
	}
	cliDocPublication.scopes = scopes
	return discoveryErr
}

// docSource carries discovery precedence independently of enumeration order.
func docSource(dp plugin.DiscoveredPlugin) docs.SourceInfo {
	tier := dp.Source
	if tier == plugin.SourceInstalled {
		tier = plugin.SourceUser
	}
	return docs.SourceInfo{Tier: tier, Rank: plugin.PluginSourceRank(dp.Source), ResolvedPath: dp.Dir}
}

func docScope(dp plugin.DiscoveredPlugin) docs.PluginDocScope {
	info := docSource(dp)
	return docs.PluginDocScope{Owner: dp.Manifest.Name, Tier: info.Tier, Rank: info.Rank}
}

type docOwnershipSnapshot func() ([]plugin.DiscoveredPlugin, map[string]string)

// RegisterManagedPluginDocs registers and refreshes against current manager ownership.
func RegisterManagedPluginDocs(pm *plugin.PluginManager, tool *mcp.DocsTool, disabled []string, projectRoots ...string) {
	discovered, owners := pm.PublicationSnapshot()
	registerDocs(discovered, owners, pm.PublicationSnapshot, tool, disabled, projectRoots...)
}

func registerInventoryDocs(discovered []plugin.DiscoveredPlugin, tool *mcp.DocsTool, disabled []string, projectRoots ...string) {
	root := ""
	if len(projectRoots) > 0 {
		root = projectRoots[0]
	}
	off := plugin.DisabledSetFromConfig(disabled)
	static := func() ([]plugin.DiscoveredPlugin, map[string]string) {
		current, err := plugin.DiscoverAllIncludingDisabledReadOnly(root, true)
		if err != nil {
			return nil, nil
		}
		return current, plugin.ProjectedPublicationOwners(current, off)
	}
	owners := plugin.ProjectedPublicationOwners(discovered, off)
	registerDocs(discovered, owners, static, tool, disabled, projectRoots...)
}

func registerDocs(discovered []plugin.DiscoveredPlugin, owners map[string]string, snapshot docOwnershipSnapshot, tool *mcp.DocsTool, disabled []string, projectRoots ...string) {
	excluded := make(map[string]bool, len(disabled))
	for name := range plugin.DisabledSetFromConfig(disabled) {
		excluded[name] = true
	}
	var sources []*docManifestSource
	for _, dp := range discovered {
		if dp.Manifest == nil || excluded[dp.Manifest.Name] {
			continue
		}
		source := &docManifestSource{dp: dp}
		if plugin.AdmitBundlePublication(dp.Manifest, owners) {
			source.publish(dp.Manifest)
		} else {
			docs.ReplacePluginTopicSet(docScope(dp), nil)
		}
		// The manager does not retain the manifest read timestamp. Never invent it.
		sources = append(sources, source)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].dp.Manifest.Name < sources[j].dp.Manifest.Name })
	roots := map[string]string{}
	if len(projectRoots) > 0 && projectRoots[0] != "" {
		roots["project"] = filepath.Join(projectRoots[0], ".weft", "plugins")
	}
	home, homeErr := os.UserHomeDir()
	if homeErr == nil {
		roots["user"] = filepath.Join(home, ".weft", "plugins")
	}
	baseline, baselineErr := docInventory(roots)
	var inventorySnapshotAt time.Time
	if baselineErr == nil && homeErr == nil && len(projectRoots) > 0 && projectRoots[0] != "" {
		inventorySnapshotAt = time.Now()
	}
	publication := &docPublication{sources: sources, ownership: snapshot, roots: roots, projectKnown: len(projectRoots) > 0 && projectRoots[0] != "", homeErr: homeErr, baseline: baseline, baselineErr: baselineErr, inventorySnapshotAt: inventorySnapshotAt}
	tool.SetTopicSetRefresh(publication.refresh)
}

// docPublication owns the boot inventory and request-time documentation refresh.
// Its lifetime is the DocsTool callback's lifetime, independent of tool routing.
type docPublication struct {
	mu                   sync.Mutex
	sources              []*docManifestSource
	ownership            docOwnershipSnapshot
	roots                map[string]string
	projectKnown         bool
	homeErr, baselineErr error
	baseline             map[string]bool
	inventorySnapshotAt  time.Time
}

func (p *docPublication) refresh() docs.TopicSetRefresh {
	p.mu.Lock()
	defer p.mu.Unlock()
	var lines []string
	report := docs.TopicSetRefresh{
		Status: make(map[docs.PluginDocScope]string), HiddenOwners: make(map[string]struct{}),
		InventorySnapshotAt: p.inventorySnapshotAt,
	}
	inventory, owners := p.ownership()
	current := make(map[string]plugin.DiscoveredPlugin, len(inventory))
	for _, dp := range inventory {
		current[dp.Manifest.Name] = dp
	}
	for _, source := range p.sources {
		scope := docScope(source.dp)
		admit := func(manifest *plugin.Manifest) bool {
			active := current[scope.Owner]
			if !source.dp.Manifest.HasProtocolOnlyComponents() && !manifest.HasProtocolOnlyComponents() &&
				(active.Manifest == nil || !active.Manifest.HasProtocolOnlyComponents()) {
				return true
			}
			return active.Manifest != nil && source.dp.Dir == active.Dir && source.dp.Source == active.Source &&
				reflect.DeepEqual(active.Manifest.Components, manifest.Components) &&
				plugin.AdmitBundlePublication(manifest, owners)
		}
		line, hidden := source.refresh(admit)
		report.Status[scope] = line
		if hidden {
			report.HiddenOwners[scope.Owner] = struct{}{}
		}
	}
	if !p.projectKnown {
		lines = append(lines, "INDETERMINATE project inventory fallback_reason=\"project root was not supplied\"")
	}
	entries, err := docInventory(p.roots)
	switch {
	case p.homeErr != nil:
		lines = append(lines, fmt.Sprintf("INDETERMINATE inventory fallback_reason=%q", p.homeErr))
	case p.baselineErr != nil:
		lines = append(lines, fmt.Sprintf("INDETERMINATE inventory fallback_reason=%q", p.baselineErr))
	case err != nil:
		lines = append(lines, fmt.Sprintf("INDETERMINATE inventory fallback_reason=%q", err))
	default:
		var changes []string
		for entry := range entries {
			if !p.baseline[entry] {
				changes = append(changes, "added "+entry)
			}
		}
		for entry := range p.baseline {
			if !entries[entry] {
				changes = append(changes, "removed "+entry)
			}
		}
		sort.Strings(changes)
		if len(changes) > 0 {
			lines = append(lines, "SNAPSHOT inventory: "+strings.Join(changes, ", ")+"; restart required to rediscover plugins")
		}
	}
	report.Inventory = lines
	return report
}

// docManifestSource fixes boot identity and never invokes discovery or lifecycle code.
type docManifestSource struct {
	dp        plugin.DiscoveredPlugin
	observed  time.Time
	digest    string
	admission string
}

func (s *docManifestSource) publish(manifest *plugin.Manifest) {
	source := docSource(s.dp)
	topics, failures := readDocDeclarations(manifest.Bundle, manifest.Name, source, s.dp.ReadFile)
	docs.ReplacePluginTopicSet(docs.PluginDocScope{Owner: manifest.Name, Tier: source.Tier, Rank: source.Rank}, topics)
	s.admission = failures
}

func readDocDeclarations(bundle *plugin.Bundle, owner string, source docs.SourceInfo, readFile func(string) ([]byte, error)) ([]docs.PluginTopicRegistration, string) {
	var topics []docs.PluginTopicRegistration
	var failures []string
	if bundle == nil {
		return nil, ""
	}
	for _, d := range bundle.Docs {
		registration := docs.PluginTopicRegistration{Topic: docs.Topic{Name: d.Topic, Description: d.Description}, Source: source, Path: d.Path, ReadFile: readFile}
		if source.Tier == plugin.SourceEmbedded {
			registration.Source.ResolvedPath = "embed://" + owner + "/" + d.Path
		} else if source.ResolvedPath != "" {
			registration.Source.ResolvedPath = filepath.Join(source.ResolvedPath, d.Path)
		}
		if d.Path == "" {
			failures = append(failures, d.Topic+": documentation path is required")
		} else if readFile == nil {
			failures = append(failures, d.Topic+": no plugin file reader")
		} else if body, err := readFile(d.Path); err != nil {
			failures = append(failures, d.Topic+": "+err.Error())
		} else {
			registration.Content = string(body)
			registration.HasSnapshot = true
		}
		topics = append(topics, registration)
	}
	return topics, strings.Join(failures, "; ")
}

func (s *docManifestSource) refresh(admit func(*plugin.Manifest) bool) (string, bool) {
	withdraw := func() (string, bool) {
		docs.ReplacePluginTopicSet(docScope(s.dp), nil)
		return fmt.Sprintf("WITHHELD %s [%s] error_kind=protocol_only_component", s.dp.Manifest.Name, docSource(s.dp).Tier), true
	}
	if admit != nil && !admit(s.dp.Manifest) {
		return withdraw()
	}
	state, mode, reason := "CURRENT", "live", ""
	if s.dp.Source == plugin.SourceEmbedded {
		state, mode, reason = "BUILD-BOUND", "embedded", "host-embedded manifest"
	} else {
		manifest, digest, err := s.readManifest()
		if err != nil {
			if admit != nil && s.dp.Manifest.HasProtocolOnlyComponents() {
				return withdraw()
			}
			state, mode, reason = "SNAPSHOT", "snapshot", err.Error()
			if s.observed.IsZero() {
				state = "INDETERMINATE"
			}
		} else {
			if admit != nil && !admit(manifest) {
				return withdraw()
			}
			s.publish(manifest)
			s.observed = time.Now().UTC()
			s.digest = digest
			if s.admission != "" {
				// read_mode describes the served BODY set; snapshot_at and
				// source_sha256 describe the MANIFEST observation.
				state, mode = "SNAPSHOT", "snapshot"
				reason = "served set incomplete or body fallback: " + s.admission
			}
		}
	}
	stamp := "unknown"
	if !s.observed.IsZero() {
		stamp = timefmt.Format(s.observed)
	}
	digest := s.digest
	if digest == "" {
		digest = "unknown"
	}
	return fmt.Sprintf("%s %s [%s] read_mode=%s snapshot_at=%s source_sha256=%s fallback_reason=%q revision_status=unknown revision_reason=%q", state, s.dp.Manifest.Name, docSource(s.dp).Tier, mode, stamp, digest, reason, "No revision attestation binds this manifest to a source revision."), false
}

func (s *docManifestSource) readManifest() (*plugin.Manifest, string, error) {
	name := "plugin.yaml"
	if s.dp.PackageJSON != nil {
		name = "plugin.json"
	}
	if s.dp.Dir == "" {
		return nil, "", fmt.Errorf("manifest path unavailable; restart required")
	}
	if s.dp.PackageJSON == nil {
		if _, err := os.Stat(filepath.Join(s.dp.Dir, "plugin.json")); err == nil {
			return nil, "", fmt.Errorf("manifest format changed to plugin.json; restart required")
		} else if !os.IsNotExist(err) {
			return nil, "", err
		}
	}
	data, err := os.ReadFile(filepath.Join(s.dp.Dir, name))
	if err != nil {
		return nil, "", err
	}
	var manifest *plugin.Manifest
	if s.dp.PackageJSON != nil {
		var pkg *plugin.PackageManifest
		pkg, err = plugin.ParsePackageManifest(data)
		if err == nil {
			manifest = pkg.ToManifest()
		}
	} else {
		manifest, err = plugin.ParseManifest(data)
	}
	if err != nil {
		return nil, "", err
	}
	if manifest.Name != s.dp.Manifest.Name {
		return nil, "", fmt.Errorf("manifest identity changed from %q to %q; restart required", s.dp.Manifest.Name, manifest.Name)
	}
	return manifest, docs.Digest(string(data)), nil
}

func docInventory(roots map[string]string) (map[string]bool, error) {
	out := map[string]bool{}
	for label, root := range roots {
		entries, err := os.ReadDir(root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			out[label+"/"+entry.Name()] = true
		}
	}
	return out, nil
}

// CompareBundledDoc compares source bytes against immutable host-packaged assets,
// independently of discovery winners and writable materialized cache contents.
func CompareBundledDoc(topic, source string) (string, *docs.BundledReference, string) {
	return docs.CompareBundledReference(bundled.FS, topic, source, func(data []byte) (string, map[string][]string, error) {
		manifest, err := plugin.ParseManifest(data)
		if err != nil {
			return "", nil, err
		}
		topics := make(map[string][]string)
		if manifest.Bundle != nil {
			for _, d := range manifest.Bundle.Docs {
				topics[d.Topic] = append(topics[d.Topic], d.Path)
			}
		}
		return manifest.Name, topics, nil
	})
}
