package install

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/internal/plugin/assets"
)

// Codex asset adapter.
//
// Codex (OpenAI) reads project context from `AGENTS.md` files. We embed
// a single managed marker-block containing all weft-managed skills,
// concatenated. The block is bracketed by sentinel HTML comments so
// repeated installs replace only the inner content, never user-authored
// text above or below.
//
// Slash commands are skipped — codex has no command surface.
//
// Scope mapping:
//   - user:    `~/.codex/AGENTS.md`
//   - project: `<repo>/AGENTS.md`
//
// Native `.agents/skills/<name>/SKILL.md` is a recent codex addition.
// We do NOT target it initially because in-the-wild codex versions
// don't yet honor it; documented as a follow-up.

const (
	// codexBlockStart is the opening sentinel. The `v=1` is a schema
	// hint so future renderers can detect older blocks and migrate.
	codexBlockStart = "<!-- weft-managed-start v=1 -->"
	// codexBlockEnd closes the block. Anything between the two sentinels
	// is treated as weft-owned and replaced wholesale on each install.
	codexBlockEnd = "<!-- weft-managed-end -->"
)

func (c *codexInstaller) agentsPath(ctx AssetContext) (string, error) {
	switch ctx.Scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".codex", "AGENTS.md"), nil
	case ScopeProject:
		if ctx.ProjectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		return filepath.Join(ctx.ProjectRoot, "AGENTS.md"), nil
	default:
		return "", fmt.Errorf("unknown scope %q", ctx.Scope)
	}
}

// ManagedIndexPath picks a private location for the codex managed
// index. Project scope keeps it under `<repo>/.weft/` because we don't
// own a `<repo>/.codex/` directory; user scope co-locates with
// AGENTS.md under `~/.codex/`. Codex is deliberately asymmetric here —
// callers MUST route through this method rather than hardcoding a
// filename, or the codex/project index would be silently misjudged.
func (c *codexInstaller) ManagedIndexPath(ctx AssetContext) (string, error) {
	switch ctx.Scope {
	case ScopeUser:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home dir: %w", err)
		}
		return filepath.Join(home, ".codex", managedIndexFilename), nil
	case ScopeProject:
		if ctx.ProjectRoot == "" {
			return "", fmt.Errorf("project scope requires a project root")
		}
		return filepath.Join(ctx.ProjectRoot, ".weft", "codex-managed-index.json"), nil
	default:
		return "", fmt.Errorf("unknown scope %q", ctx.Scope)
	}
}

func (c *codexInstaller) PlanAssets(
	ctx AssetContext,
	readSourceFile func(plugin, path string) ([]byte, error),
) (*AssetPlan, error) {
	agentsPath, err := c.agentsPath(ctx)
	if err != nil {
		return nil, err
	}
	indexPath, err := c.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	prevIdx, err := readManagedIndex(indexPath)
	if err != nil {
		return nil, err
	}

	plan := newAssetPlanShell(c.Name(), ctx.Scope, indexPath, ctx.WeftVersion)
	c.collectSkippedSlashCommands(plan, ctx)

	// When codex CLI is new enough, route to the native
	// `.agents/skills/<stem>/SKILL.md` writer. Otherwise fall back to
	// the marker-block writer in AGENTS.md. Detection is cached for the
	// process lifetime.
	if detectCodexNativeSkillsSupported() {
		if err := c.planNativeSkills(plan, ctx, prevIdx, agentsPath, readSourceFile); err != nil {
			return nil, err
		}
		stableSortPlan(plan)
		return plan, nil
	}

	skills := c.collectTargetingSkills(ctx)
	if len(skills) == 0 {
		if err := c.handleNoSkillsTargeting(plan, agentsPath, prevIdx, ctx.Force); err != nil {
			return nil, err
		}
		stableSortPlan(plan)
		return plan, nil
	}

	blockBody, err := renderCodexManagedBlock(skills, readSourceFile)
	if err != nil {
		return nil, err
	}
	if err := c.planBlockUpdate(plan, agentsPath, prevIdx, blockBody, ctx.Force); err != nil {
		return nil, err
	}
	stableSortPlan(plan)
	return plan, nil
}

// newAssetPlanShell builds a fresh AssetPlan with NewIndex header
// populated. Used by both PlanAssets and PlanUninstall on codex.
func newAssetPlanShell(client string, scope Scope, indexPath, weftVersion string) *AssetPlan {
	return &AssetPlan{
		Client:    client,
		Scope:     scope,
		IndexPath: indexPath,
		NewIndex: &ManagedIndex{
			SchemaVersion: ManagedIndexSchemaVersion,
			WeftVersion:   weftVersion,
			Client:        client,
			Scope:         string(scope),
		},
	}
}

// collectSkippedSlashCommands records every slash command that
// targets codex as a SkippedWarning. Codex has no slash command
// surface; the warning surfaces in dry-run output so operators see
// the silent loss.
func (c *codexInstaller) collectSkippedSlashCommands(plan *AssetPlan, ctx AssetContext) {
	for i := range ctx.Merged.SlashCommands {
		cmd := &ctx.Merged.SlashCommands[i]
		if !targetClientMatches(c.Name(), cmd.TargetClients) {
			continue
		}
		plan.Skipped = append(plan.Skipped, AssetSkipped{
			SourcePlugin: cmd.SourcePlugin,
			SourceID:     cmd.SourceID,
			AssetType:    AssetTypeSlashCommand,
			Reason:       "codex: no slash-command surface — install nothing",
		})
	}
}

// collectTargetingSkills filters merged.Skills to those that target
// codex (or are unscoped).
func (c *codexInstaller) collectTargetingSkills(ctx AssetContext) []*assets.MergedSkill {
	skills := make([]*assets.MergedSkill, 0, len(ctx.Merged.Skills))
	for i := range ctx.Merged.Skills {
		s := &ctx.Merged.Skills[i]
		if !targetClientMatches(c.Name(), s.TargetClients) {
			continue
		}
		skills = append(skills, s)
	}
	return skills
}

// handleNoSkillsTargeting handles the empty-skills case: if a block
// was previously written, it must be stripped (or drift-skipped).
func (c *codexInstaller) handleNoSkillsTargeting(plan *AssetPlan, agentsPath string, prevIdx *ManagedIndex, force bool) error {
	if len(prevIdx.Entries) == 0 {
		return nil
	}
	drift, ok, err := codexDriftCheck(agentsPath, prevIdx, force)
	if err != nil {
		return err
	}
	if !ok {
		plan.Drift = append(plan.Drift, drift)
		plan.NewIndex.Entries = append(plan.NewIndex.Entries, prevIdx.Entries...)
		return nil
	}
	plan.Removals = append(plan.Removals, AssetRemoval{
		Path:   agentsPath,
		Reason: "no skills target codex anymore — strip managed block",
		Entry:  prevIdx.Entries[0],
	})
	return nil
}

// planBlockUpdate computes the AssetWrite (or no-op / drift) for the
// case where there ARE skills targeting codex. Mutates plan in place.
func (c *codexInstaller) planBlockUpdate(plan *AssetPlan, agentsPath string, prevIdx *ManagedIndex, blockBody string, force bool) error {
	desiredHash := hashContent([]byte(blockBody))
	prevEntry := IndexEntry{}
	if len(prevIdx.Entries) > 0 {
		prevEntry = prevIdx.Entries[0]
	}

	// Unchanged-content fast path. Confirm AGENTS.md still hosts the
	// block; treat a vanished block as drift so we don't silently
	// re-add content the user explicitly removed.
	if prevEntry.ContentHash == desiredHash {
		fileBytes, err := readAgentsFile(agentsPath)
		if err != nil {
			return err
		}
		gotBlock, _ := extractCodexBlock(fileBytes)
		gotHash := hashContent([]byte(gotBlock))
		if gotHash != desiredHash {
			if force {
				slog.Info(
					"force re-publish of codex managed block; on-disk block diverged from index",
					"path", agentsPath,
					"asset_type", string(prevEntry.AssetType),
					"source_plugin", prevEntry.SourcePlugin,
					"source_id", prevEntry.SourceID,
					"prior_disk_hash", gotHash,
					"index_hash", prevEntry.ContentHash,
				)
				// Fall through to the splice path below by clearing the
				// fast-path early-return — we want to re-emit the block.
				existing, err := readAgentsFile(agentsPath)
				if err != nil {
					return err
				}
				newFileBytes := spliceCodexBlock(existing, blockBody)
				entry := IndexEntry{
					Path:         agentsPath,
					AssetType:    AssetTypeAgentsMDBlock,
					SourcePlugin: "weft-managed",
					SourceID:     "agents-md-block",
					ContentHash:  desiredHash,
				}
				plan.Writes = append(plan.Writes, AssetWrite{
					Path:     agentsPath,
					Bytes:    newFileBytes,
					Mode:     0o644,
					Entry:    entry,
					IsUpdate: prevEntry.Path != "",
				})
				plan.NewIndex.Entries = append(plan.NewIndex.Entries, entry)
				return nil
			}
			plan.Drift = append(plan.Drift, AssetDriftSkipped{
				Path:   agentsPath,
				Reason: "codex managed block in AGENTS.md was modified or removed by user",
				Entry:  prevEntry,
			})
			plan.NewIndex.Entries = append(plan.NewIndex.Entries, prevEntry)
			return nil
		}
		plan.NewIndex.Entries = append(plan.NewIndex.Entries, prevEntry)
		return nil
	}

	// Content changed. Refuse to overwrite if the user edited it
	// (unless force=true).
	if prevEntry.Path != "" {
		drift, ok, err := codexDriftCheck(agentsPath, prevIdx, force)
		if err != nil {
			return err
		}
		if !ok {
			plan.Drift = append(plan.Drift, drift)
			plan.NewIndex.Entries = append(plan.NewIndex.Entries, prevEntry)
			return nil
		}
	}

	existing, err := readAgentsFile(agentsPath)
	if err != nil {
		return err
	}
	newFileBytes := spliceCodexBlock(existing, blockBody)
	entry := IndexEntry{
		Path:         agentsPath,
		AssetType:    AssetTypeAgentsMDBlock,
		SourcePlugin: "weft-managed",
		SourceID:     "agents-md-block",
		ContentHash:  desiredHash,
	}
	plan.Writes = append(plan.Writes, AssetWrite{
		Path:     agentsPath,
		Bytes:    newFileBytes,
		Mode:     0o644,
		Entry:    entry,
		IsUpdate: prevEntry.Path != "",
	})
	plan.NewIndex.Entries = append(plan.NewIndex.Entries, entry)
	return nil
}

// codexDriftCheck verifies that the previously-written block content
// still matches what's on disk. If not, the user edited it; we refuse
// to overwrite (unless force=true).
//
// When force=true and drift is detected, codexDriftCheck returns ok=true
// (allowing the caller to overwrite/strip) and emits a slog.Info audit
// record carrying the prior on-disk block hash and the index hash.
// Behavior matches classifyDrift's force semantics so an operator using
// --force gets uniform overrides across every adapter.
func codexDriftCheck(agentsPath string, prevIdx *ManagedIndex, force bool) (AssetDriftSkipped, bool, error) {
	if len(prevIdx.Entries) == 0 {
		return AssetDriftSkipped{}, true, nil
	}
	prev := prevIdx.Entries[0]
	fileBytes, err := readAgentsFile(agentsPath)
	if err != nil {
		return AssetDriftSkipped{}, false, err
	}
	gotBlock, ok := extractCodexBlock(fileBytes)
	if !ok {
		if force {
			slog.Info(
				"force overwrite of codex managed block; block missing from AGENTS.md",
				"path", agentsPath,
				"asset_type", string(prev.AssetType),
				"source_plugin", prev.SourcePlugin,
				"source_id", prev.SourceID,
				"prior_disk_hash", "<absent>",
				"index_hash", prev.ContentHash,
			)
			return AssetDriftSkipped{}, true, nil
		}
		// Block missing — user removed it. Treat as drift, refuse to
		// re-add silently. Operator can `weft uninstall` to clear the
		// orphan index entry, or pass --force to re-publish the block.
		return AssetDriftSkipped{
			Path:   agentsPath,
			Reason: "codex managed block missing from AGENTS.md (user removed it?)",
			Entry:  prev,
		}, false, nil
	}
	gotHash := hashContent([]byte(gotBlock))
	if gotHash != prev.ContentHash {
		if force {
			slog.Info(
				"force overwrite of codex managed block; on-disk block hash differs from index",
				"path", agentsPath,
				"asset_type", string(prev.AssetType),
				"source_plugin", prev.SourcePlugin,
				"source_id", prev.SourceID,
				"prior_disk_hash", gotHash,
				"index_hash", prev.ContentHash,
			)
			return AssetDriftSkipped{}, true, nil
		}
		return AssetDriftSkipped{
			Path:   agentsPath,
			Reason: "codex managed block in AGENTS.md was edited by user",
			Entry:  prev,
		}, false, nil
	}
	return AssetDriftSkipped{}, true, nil
}

// readAgentsFile reads AGENTS.md or returns nil if absent.
func readAgentsFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return data, nil
}

// extractCodexBlock returns the bytes between the start and end
// sentinels (exclusive). The second return is false if no block is
// present. The returned bytes are the raw inner content — the calling
// layer is responsible for hashing or rendering.
func extractCodexBlock(file []byte) (string, bool) {
	startIdx := bytes.Index(file, []byte(codexBlockStart))
	if startIdx < 0 {
		return "", false
	}
	innerStart := startIdx + len(codexBlockStart)
	// Skip the newline that follows the start sentinel, if any.
	if innerStart < len(file) && file[innerStart] == '\n' {
		innerStart++
	} else if innerStart+1 < len(file) && file[innerStart] == '\r' && file[innerStart+1] == '\n' {
		innerStart += 2
	}
	endIdx := bytes.Index(file[innerStart:], []byte(codexBlockEnd))
	if endIdx < 0 {
		return "", false
	}
	inner := file[innerStart : innerStart+endIdx]
	// Trim the trailing newline that precedes the end sentinel.
	inner = bytes.TrimRight(inner, "\r\n")
	return string(inner), true
}

// spliceCodexBlock returns existing AGENTS.md content with the managed
// block inserted/replaced. If the existing file has no block, the new
// block is appended (preceded by a blank line if the existing file
// has content). If a block is present, only the inner content is
// replaced — the sentinel comments stay where they are.
func spliceCodexBlock(existing []byte, blockBody string) []byte {
	startIdx := bytes.Index(existing, []byte(codexBlockStart))
	if startIdx < 0 {
		// Append.
		var out bytes.Buffer
		if len(existing) > 0 {
			out.Write(existing)
			if !bytes.HasSuffix(existing, []byte("\n")) {
				out.WriteByte('\n')
			}
			if !bytes.HasSuffix(out.Bytes(), []byte("\n\n")) {
				out.WriteByte('\n')
			}
		}
		out.WriteString(codexBlockStart)
		out.WriteByte('\n')
		out.WriteString(blockBody)
		out.WriteByte('\n')
		out.WriteString(codexBlockEnd)
		out.WriteByte('\n')
		return out.Bytes()
	}
	// Replace inner content.
	endIdx := bytes.Index(existing[startIdx:], []byte(codexBlockEnd))
	if endIdx < 0 {
		// Truncated marker pair — repair by treating the rest of the
		// file as content above the marker, then append a fresh block.
		return spliceCodexBlock(existing[:startIdx], blockBody)
	}
	endIdx += startIdx
	var out bytes.Buffer
	out.Write(existing[:startIdx])
	out.WriteString(codexBlockStart)
	out.WriteByte('\n')
	out.WriteString(blockBody)
	out.WriteByte('\n')
	out.WriteString(codexBlockEnd)
	tail := existing[endIdx+len(codexBlockEnd):]
	out.Write(tail)
	if !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
		out.WriteByte('\n')
	}
	return out.Bytes()
}

// stripCodexBlock removes the managed block from existing content,
// preserving everything else. Used by uninstall.
func stripCodexBlock(existing []byte) []byte {
	startIdx := bytes.Index(existing, []byte(codexBlockStart))
	if startIdx < 0 {
		return existing
	}
	endIdx := bytes.Index(existing[startIdx:], []byte(codexBlockEnd))
	if endIdx < 0 {
		return existing[:startIdx]
	}
	endIdx += startIdx + len(codexBlockEnd)
	// Skip a trailing newline after the end sentinel so we don't leave
	// a stray blank line.
	if endIdx < len(existing) && existing[endIdx] == '\n' {
		endIdx++
	}
	out := append([]byte{}, existing[:startIdx]...)
	out = append(out, existing[endIdx:]...)
	// Collapse any double blank lines we just produced at the splice
	// point so AGENTS.md doesn't accumulate vertical whitespace across
	// install/uninstall cycles.
	out = bytes.ReplaceAll(out, []byte("\n\n\n"), []byte("\n\n"))
	out = bytes.TrimRight(out, "\r\n")
	if len(out) > 0 {
		out = append(out, '\n')
	}
	return out
}

// renderCodexManagedBlock builds the inner block bytes (between
// sentinels) for one or more skills targeting codex.
//
// Format:
//
//	# Skills (managed by weft)
//
//	## <plugin>/<skill-id>
//
//	<provenance>
//
//	<body, source frontmatter stripped>
//
// Body trimming: source frontmatter is removed because it contains
// claude-code's `name`/`description` keys that have no meaning here;
// the section heading and provenance line carry the same information
// in markdown form.
func renderCodexManagedBlock(skills []*assets.MergedSkill, readSourceFile func(plugin, path string) ([]byte, error)) (string, error) {
	var b strings.Builder
	b.WriteString("# Skills (managed by weft)\n\n")
	b.WriteString("These skill descriptions are auto-generated by `weft install`. Do not edit between the markers — your edits will be overwritten on the next install. Use `weft uninstall --client codex` to remove this block cleanly.\n\n")
	for _, s := range skills {
		src, err := readSourceFile(s.SourcePlugin, s.Path)
		if err != nil {
			return "", fmt.Errorf("read skill %s/%s from %s: %w", s.SourcePlugin, s.SourceID, s.Path, err)
		}
		_, body := splitFrontmatter(src)
		fmt.Fprintf(&b, "## %s/%s\n\n", s.SourcePlugin, s.SourceID)
		header := provenanceHeader{
			SourcePlugin:  s.SourcePlugin,
			SourceID:      s.SourceID,
			RequestedStem: s.RequestedInstallStem,
			FinalStem:     s.InstallFilename,
		}
		// We can't compute a content-hash for the comment here without
		// a chicken-and-egg loop; codex uses a placeholder because the
		// outer block hash is what the index records.
		header.ContentHashShort = "sha256:000000000000"
		b.WriteString(header.String())
		b.WriteString("\n\n")
		bodyStr := strings.TrimSpace(string(body))
		b.WriteString(bodyStr)
		b.WriteString("\n\n")
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func (c *codexInstaller) ApplyAssets(plan *AssetPlan) error {
	for _, w := range plan.Writes {
		if err := atomicWrite(w.Path, w.Bytes, w.Mode); err != nil {
			return fmt.Errorf("write %s: %w", w.Path, err)
		}
	}
	for _, r := range plan.Removals {
		if r.Entry.AssetType == AssetTypeAgentsMDBlock {
			data, err := readAgentsFile(r.Path)
			if err != nil {
				return err
			}
			stripped := stripCodexBlock(data)
			if len(bytes.TrimSpace(stripped)) == 0 {
				if err := os.Remove(r.Path); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remove %s: %w", r.Path, err)
				}
			} else {
				if err := atomicWrite(r.Path, stripped, 0o644); err != nil {
					return fmt.Errorf("strip block from %s: %w", r.Path, err)
				}
			}
		} else {
			if err := os.Remove(r.Path); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove %s: %w", r.Path, err)
			}
			// Best-effort: prune empty parent dirs we own (the
			// per-skill `<root>/.agents/skills/<stem>/` directory and
			// any newly-empty ancestor under skills/).
			_ = pruneEmptyDirsUpTo(r.Path, plan.IndexPath)
		}
	}
	if len(plan.NewIndex.Entries) == 0 && len(plan.Removals) > 0 && len(plan.Drift) == 0 {
		return removeManagedIndex(plan.IndexPath)
	}
	return writeManagedIndex(plan.IndexPath, plan.NewIndex)
}

func (c *codexInstaller) PlanUninstall(ctx AssetContext) (*AssetPlan, error) {
	indexPath, err := c.ManagedIndexPath(ctx)
	if err != nil {
		return nil, err
	}
	prevIdx, err := readManagedIndex(indexPath)
	if err != nil {
		return nil, err
	}
	plan := &AssetPlan{
		Client:    c.Name(),
		Scope:     ctx.Scope,
		IndexPath: indexPath,
		NewIndex: &ManagedIndex{
			SchemaVersion: ManagedIndexSchemaVersion,
			WeftVersion:   ctx.WeftVersion,
			Client:        c.Name(),
			Scope:         string(ctx.Scope),
		},
	}
	for _, e := range prevIdx.Entries {
		// Codex uninstall has its own drift policy: if the block was
		// edited, we still strip it (uninstall is destructive of weft
		// content, not user content); only refuse if AGENTS.md no
		// longer exists or the block already vanished.
		fileBytes, err := readAgentsFile(e.Path)
		if err != nil {
			return nil, err
		}
		if _, ok := extractCodexBlock(fileBytes); !ok {
			// Block already gone. Drop the index entry silently.
			continue
		}
		plan.Removals = append(plan.Removals, AssetRemoval{
			Path:   e.Path,
			Reason: "uninstall — strip codex managed block",
			Entry:  e,
		})
	}
	stableSortPlan(plan)
	return plan, nil
}
