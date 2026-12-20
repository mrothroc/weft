package docregions

import (
	"bytes"
	"context"
	"fmt"
	"sort"
)

type verificationScope uint8

const (
	verificationSnapshot verificationScope = iota
	verificationDocument
	verificationEntry
)

// verificationFindingScopes is Verify's continuation policy: registry, discovery,
// root and lock failures invalidate the snapshot; read/parser failures exclude
// the entire document; coverage failures exclude only affected entries.
// TestVerificationFindingScopesCoverEmittedCodes derives codes from production
// sources so newly emitted codes require an explicit classification here.
var verificationFindingScopes = map[string]verificationScope{
	"registry_unreadable":   verificationSnapshot,
	"registry_invalid_utf8": verificationSnapshot,
	"malformed_registry":    verificationSnapshot,
	"git_output_too_large":  verificationSnapshot,
	"git_discovery_failed":  verificationSnapshot,
	"invalid_git_path":      verificationSnapshot,
	"repository_unreadable": verificationSnapshot,
	"lock_failed":           verificationSnapshot,
	"lock_cancelled":        verificationSnapshot,
	"lock_unsupported":      verificationSnapshot,
	"document_unreadable":   verificationDocument,
	"symlink_escape":        verificationDocument,
	"invalid_utf8":          verificationDocument,
	"mixed_newlines":        verificationDocument,
	"nested_region":         verificationDocument,
	"unmatched_close":       verificationDocument,
	"mismatched_id":         verificationDocument,
	"malformed_marker":      verificationDocument,
	"unmatched_open":        verificationDocument,
	"duplicate_id":          verificationEntry,
	"orphan_region":         verificationEntry,
	"target_mismatch":       verificationEntry,
	"dead_entry":            verificationEntry,

	// Generator and write findings do not reach snapshot classification today.
	// Classify them too, avoiding a separately maintained phase-exclusion list.
	// Generator failures affect one entry; write failures affect one document.
	"generator_output_too_large":   verificationEntry,
	"generator_failed":             verificationEntry,
	"generator_build_failed":       verificationEntry,
	"generator_timeout":            verificationEntry,
	"generator_start_failed":       verificationEntry,
	"generator_cancelled":          verificationEntry,
	"generator_invalid_utf8":       verificationEntry,
	"generator_empty_output":       verificationEntry,
	"generator_marker_injection":   verificationEntry,
	"generator_target_unavailable": verificationEntry,
	"generator_newline_mismatch":   verificationEntry,
	"nondeterministic_generator":   verificationEntry,
	"stale_region":                 verificationEntry,
	// A coverage finding about the registry's contents (readable and evaluated,
	// just empty under Paranoid). It excludes no document and no entry.
	"empty_generator_registry": verificationEntry,
	"target_read_only":         verificationDocument,
	"concurrent_edit":          verificationDocument,
	"write_failed":             verificationDocument,
}

func verificationFindingScope(code string) verificationScope {
	if scope, ok := verificationFindingScopes[code]; ok {
		return scope
	}
	// Unknown codes fail closed: they may describe an unusable snapshot.
	return verificationSnapshot
}

func abortedVerification(findings []Finding) Report {
	for i := range findings {
		if verificationFindingScope(findings[i].Code) == verificationSnapshot {
			findings[i].Description += " Verification could not evaluate region currency; no generators were run."
		}
	}
	return finishReport("verify", sortedFindings(findings))
}

type verificationEntryResolved struct {
	generator generator
	document  *document
	region    region
}

func resolveVerificationEntries(snapshot repositorySnapshot, findings []Finding) []verificationEntryResolved {
	excludedDocs := map[string]bool{}
	excludedIDs := map[string]bool{}
	for _, finding := range findings {
		switch verificationFindingScope(finding.Code) {
		case verificationDocument:
			excludedDocs[finding.File] = true
			if finding.ID != "" {
				excludedIDs[finding.ID] = true
			}
		case verificationEntry:
			excludedIDs[finding.ID] = true
		}
	}
	// Recovered regions in a malformed document cannot establish uniqueness,
	// even when another occurrence is in a structurally valid document.
	for path := range excludedDocs {
		if doc := snapshot.docs[path]; doc != nil {
			for _, parsed := range doc.Regions {
				excludedIDs[parsed.ID] = true
			}
		}
	}
	var entries []verificationEntryResolved
	for id, gen := range snapshot.registry.Generators {
		if excludedIDs[id] || excludedDocs[gen.Target] {
			continue
		}
		doc := snapshot.docs[gen.Target]
		regions := snapshot.regions[id]
		if doc == nil || len(regions) != 1 {
			continue
		}
		for _, parsed := range regions {
			if parsed.File == gen.Target {
				entries = append(entries, verificationEntryResolved{gen, doc, parsed})
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].generator.ID < entries[j].generator.ID })
	return entries
}

// verifyEntries retains independent successes and failures. Sync intentionally
// keeps its existing fail-fast runGenerators path. Each operation owns its builds.
func verifyEntries(ctx context.Context, root string, entries []verificationEntryResolved, opts Options) []Finding {
	builds := newGeneratorBuilds(root, opts.BuildGoGenerators)
	defer builds.close()
	if len(entries) > 0 && opts.PrepareCache != nil {
		paths, err := opts.PrepareCache()
		if err != nil {
			return []Finding{operationalFinding("generator_start_failed", RegistryPath, "", "Cannot prepare generator caches.", err.Error())}
		}
		builds.cache = paths
	}
	var findings []Finding
	prepared := make([]verificationEntryResolved, 0, len(entries))
	for _, entry := range entries {
		gen, finding := builds.prepare(ctx, entry.generator)
		if finding != nil {
			findings = append(findings, *finding)
			continue
		}
		entry.generator = gen
		prepared = append(prepared, entry)
	}
	run := func(entry verificationEntryResolved) ([]byte, *Finding) {
		if err := ctx.Err(); err != nil {
			finding := operationalFinding("generator_cancelled", entry.generator.Target, entry.generator.ID,
				fmt.Sprintf("Generator %q was not evaluated: %v", entry.generator.ID, err),
				"Retry verification with an active context.")
			return nil, &finding
		}
		return runGeneratorWithCache(ctx, root, entry.generator, entry.document, builds.cache)
	}
	for _, entry := range prepared {
		output, finding := run(entry)
		if finding != nil {
			findings = append(findings, *finding)
			continue
		}
		if opts.Paranoid {
			second, finding := run(entry)
			if finding != nil {
				findings = append(findings, *finding)
				continue
			}
			if !bytes.Equal(output, second) {
				findings = append(findings, policyFinding(
					"nondeterministic_generator", "HIGH", entry.generator.Target, entry.generator.ID,
					fmt.Sprintf("Generator %q emitted different bytes in two consecutive runs.", entry.generator.ID),
					"Remove timestamps, randomness, host data, and unsorted iteration; then rerun verify --paranoid.",
				))
				continue
			}
		}
		parsed := entry.region
		if !bytes.Equal(entry.document.Data[parsed.BodyStart:parsed.BodyEnd], output) {
			findings = append(findings, policyFinding(
				"stale_region", "HIGH", parsed.File, parsed.ID,
				fmt.Sprintf("Generated region %q does not match its generator's current output.", parsed.ID),
				"Run 'weft doc-regions sync', review the Markdown diff, then rerun verify.",
			))
		}
	}
	if err := ctx.Err(); err != nil {
		for _, finding := range findings {
			if finding.Code == "generator_cancelled" {
				return findings
			}
		}
		// Cancellation after all entries completed (or with no entries) still
		// invalidates the run. Empty File/ID deliberately denotes the whole run,
		// preventing a cancelled verification from reporting current:true.
		findings = append(findings, operationalFinding("generator_cancelled", "", "",
			fmt.Sprintf("Verification was cancelled: %v", err), "Retry verification with an active context."))
	}
	return findings
}
