package docregions

import (
	"context"
	"fmt"
	"os"
	"sort"
)

// List reports coverage without executing any generator.
func List(ctx context.Context, root string, opts Options) Report {
	release, finding := acquireRegistryLock(ctx, root, false)
	if finding != nil {
		return finishReport("list", []Finding{*finding})
	}
	defer release()

	snapshot, findings := loadAndScan(ctx, root, opts.IncludeUntracked)
	report := finishReport("list", findings)
	report.Regions, report.Documents = coverageRows(snapshot)
	return report
}

// Verify executes each registered generator once (twice under Paranoid) and
// compares its exact output with the declared target region. It never writes.
func Verify(ctx context.Context, root string, opts Options) Report {
	release, finding := acquireRegistryLock(ctx, root, false)
	if finding != nil {
		return abortedVerification([]Finding{*finding})
	}
	defer release()

	snapshot, findings := loadAndScan(ctx, root, opts.IncludeUntracked)
	for _, finding := range findings {
		if verificationFindingScope(finding.Code) == verificationSnapshot {
			return abortedVerification(findings)
		}
	}
	entries := resolveVerificationEntries(snapshot, findings)
	// A paranoid double-run over zero generators certifies nothing, so it fails
	// closed rather than reporting current. Scoped to Paranoid deliberately:
	// single-pass verify backs the compiled docs_current transition gate, which
	// runs in projects where declaring no generators is legitimate. An ABSENT
	// registry needs no case here — acquireRegistryLock/loadAndScan already
	// refuse it as registry_unreadable on both paths.
	if opts.Paranoid && len(snapshot.registry.Generators) == 0 {
		findings = append(findings, policyFinding(
			"empty_generator_registry", "HIGH", RegistryPath, "",
			fmt.Sprintf("The generator registry %s declares zero generators, so a double-run verifies nothing.", RegistryPath),
			"Register at least one generator in .weft/doc-generators.yaml, then rerun verify --paranoid.",
		))
	}
	findings = append(findings, verifyEntries(ctx, root, entries, opts)...)
	return finishReport("verify", sortedFindings(findings))
}

// Sync evaluates and validates every generator before preparing or replacing
// any target. It then atomically replaces each changed file.
func Sync(ctx context.Context, root string, opts Options) Report {
	return syncWithRename(ctx, root, opts, os.Rename)
}

func syncWithRename(ctx context.Context, root string, opts Options, renameFile func(string, string) error) Report {
	release, finding := acquireRegistryLock(ctx, root, true)
	if finding != nil {
		return finishReport("sync", []Finding{*finding})
	}
	defer release()

	snapshot, findings := loadAndScan(ctx, root, opts.IncludeUntracked)
	// Sync writes; it must never write from an inconsistent registry.
	// Verify deliberately continues with independently resolvable regions.
	if len(findings) > 0 {
		return finishReport("sync", sortedFindings(findings))
	}
	outputs, generatedFindings := runGenerators(ctx, root, snapshot, opts)
	if len(generatedFindings) > 0 {
		return finishReport("sync", sortedFindings(generatedFindings))
	}
	updates := buildUpdates(snapshot, outputs)
	changed, writeFinding := commitUpdates(updates, renameFile)
	if writeFinding != nil {
		report := finishReport("sync", []Finding{*writeFinding})
		report.Changed = changed
		return report
	}
	report := finishReport("sync", nil)
	report.Changed = changed
	return report
}

func loadAndScan(ctx context.Context, root string, includeUntracked bool) (repositorySnapshot, []Finding) {
	reg, finding := loadRegistry(root)
	if finding != nil {
		return repositorySnapshot{}, []Finding{*finding}
	}
	snapshot := scanRepository(ctx, root, reg, includeUntracked)
	findings := append([]Finding(nil), snapshot.findings...)
	findings = append(findings, coverageFindings(snapshot)...)
	return snapshot, findings
}

func coverageFindings(snapshot repositorySnapshot) []Finding {
	var findings []Finding
	docPaths := sortedDocumentPaths(snapshot.docs)
	for _, path := range docPaths {
		doc := snapshot.docs[path]
		for _, parsed := range doc.Regions {
			gen, ok := snapshot.registry.Generators[parsed.ID]
			if !ok {
				findings = append(findings, policyFinding(
					"orphan_region", "MEDIUM", path, parsed.ID,
					fmt.Sprintf("Generated region %q has no registry entry.", parsed.ID),
					"Register the generator and target, or remove the generated-region markers.",
				))
				continue
			}
			if gen.Target != path {
				findings = append(findings, policyFinding(
					"target_mismatch", "MEDIUM", path, parsed.ID,
					fmt.Sprintf("Region %q is in %s, but its registry target is %s.", parsed.ID, path, gen.Target),
					"Move the region to the declared target or update the registry target.",
				))
			}
		}
	}

	ids := make([]string, 0, len(snapshot.registry.Generators))
	for id := range snapshot.registry.Generators {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		gen := snapshot.registry.Generators[id]
		matches := 0
		for _, parsed := range snapshot.regions[id] {
			if parsed.File == gen.Target {
				matches++
			}
		}
		if matches == 1 {
			continue
		}
		description := fmt.Sprintf("Registry entry %q is not used by a matching region in %s.", id, gen.Target)
		if _, ok := snapshot.docs[gen.Target]; !ok {
			description = fmt.Sprintf("Registry target %s for %q is missing from the discovered Markdown set.", gen.Target, id)
		}
		findings = append(findings, policyFinding(
			"dead_entry", "MEDIUM", gen.Target, id, description,
			"Restore the declared target region or remove the unused registry entry.",
		))
	}
	return findings
}

func coverageRows(snapshot repositorySnapshot) ([]RegionStatus, []DocumentStatus) {
	var regions []RegionStatus
	var documents []DocumentStatus
	for _, path := range sortedDocumentPaths(snapshot.docs) {
		doc := snapshot.docs[path]
		documents = append(documents, DocumentStatus{File: path, RegionCount: len(doc.Regions)})
		for _, parsed := range doc.Regions {
			gen, ok := snapshot.registry.Generators[parsed.ID]
			regions = append(regions, RegionStatus{
				File: path, ID: parsed.ID, RegistryPresent: ok, TargetMatch: ok && gen.Target == path,
			})
		}
	}
	if regions == nil {
		regions = []RegionStatus{}
	}
	if documents == nil {
		documents = []DocumentStatus{}
	}
	return regions, documents
}

func sortedDocumentPaths(docs map[string]*document) []string {
	paths := make([]string, 0, len(docs))
	for path := range docs {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func sortedFindings(findings []Finding) []Finding {
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Code < b.Code
	})
	return findings
}
