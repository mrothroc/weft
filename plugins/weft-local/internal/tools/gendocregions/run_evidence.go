package main

import (
	"fmt"
	"reflect"
	"strings"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

// Validate extraction before printing any region: an incomplete catalog/schema
// must not replace a served contract with an empty or misleading success body.
func requireRunEvidence() {
	names := gatecatalog.ProductionEvidenceGates()
	if len(names) == 0 {
		fail("production evidence gate extraction is empty")
	}
	seen := map[string]bool{}
	for _, name := range names {
		if strings.TrimSpace(name) == "" || seen[name] {
			fail("production evidence gate extraction is degenerate")
		}
		seen[name] = true
		found := false
		for _, entry := range gatecatalog.Entries {
			if entry.Name == name {
				found = true
				break
			}
		}
		if !found {
			fail("production evidence gate %q is absent from the runtime catalog", name)
		}
	}
	if gatecatalog.NoChangeVersion <= 0 || gatecatalog.NoChangePayloadBytes <= 0 || gatecatalog.NoChangeOutputWindowBytes < gatecatalog.NoChangePayloadBytes || gatecatalog.NoChangeOpen == "" || gatecatalog.NoChangeClose == "" || gatecatalog.NoChangeOpen == gatecatalog.NoChangeClose || strings.TrimSpace(gatecatalog.StandaloneVerdictLabel) == "" {
		fail("production evidence limits/channel extraction is degenerate")
	}
	requireEvidenceFields(gatecatalog.NoChangeFields())
	requireEvidenceFields(gatecatalog.NoChangeCheckFields())
	_ = neutralEvidenceFields()
}
func requireEvidenceFields(fields []gatecatalog.EvidenceField) {
	if len(fields) == 0 {
		fail("no-change field extraction is empty")
	}
	seen := map[string]bool{}
	for _, field := range fields {
		if strings.TrimSpace(field.Name) == "" || strings.TrimSpace(field.Type) == "" || seen[field.Name] || !field.Required || field.MaxBytes < 0 || field.MaxItems < 0 {
			fail("no-change field extraction is degenerate: %q", field.Name)
		}
		if strings.Contains(field.Type, "string") && field.MaxBytes <= 0 || strings.Contains(field.Type, "array") && field.MaxItems <= 0 {
			fail("no-change field limit extraction is degenerate: %q", field.Name)
		}
		seen[field.Name] = true
	}
}

func printRunEvidence() {
	names := gatecatalog.ProductionEvidenceGates()
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = "`" + name + "`"
	}
	fmt.Print("\n### Managed run production evidence\n\n")
	fmt.Printf("Participating gates: %s. For fresh managed runs, each requires a clean committed snapshot with commits since allocation, or valid executor-declared no-change evidence, in addition to its ordinary checks.\n\n", strings.Join(quoted, ", "))
	fields := neutralEvidenceFields()
	fmt.Printf("The producer supplies `%s=true`, `%s` (`%s=true`, `%s`, `%s`), and the opaque completed `%s`. The committed reference contains `%s`.\n\n", fields[0], fields[1], fields[3], fields[4], fields[5], fields[2], strings.Join(fields[7:], "`, `"))
	fmt.Printf("For a private checkout, the snapshot also carries `%s`, the absolute path to the checkout’s Git common directory. Verification checks that directory while the receipt identifies the retained source branch.\n\n", fields[6])
	fmt.Printf("Non-managed calls preserve their ordinary verdict and carry the INFO label: **%s**.\n\n", gatecatalog.StandaloneVerdictLabel)
	fmt.Printf("Payload version: **%d**. Encoded payload: **%d bytes** maximum. Completed stdout inspection: **%d bytes** maximum (final suffix).\n\n", gatecatalog.NoChangeVersion, gatecatalog.NoChangePayloadBytes, gatecatalog.NoChangeOutputWindowBytes)
	fmt.Println("| Field | Type | Required | Max UTF-8 bytes | Max entries |")
	fmt.Println("|---|---|---|---|---|")
	printEvidenceFields("", gatecatalog.NoChangeFields())
	printEvidenceFields("checks[].", gatecatalog.NoChangeCheckFields())
	fmt.Printf("\nBlock delimiters: `%s` and `%s`. See the provider-neutral block requirement in `sdlc-contract/workflows/prompt-capabilities.md`. Structured producers may supply `artifact: {\"no_change\": <payload>}` instead.\n", gatecatalog.NoChangeOpen, gatecatalog.NoChangeClose)
	fmt.Println("The v1 objects are closed: required fields cannot be null, duplicate or unknown keys and trailing JSON are refused, strings must be nonblank valid UTF-8 and not placeholder values after trimming and case-folding, and check names are distinct after whitespace trimming with case preserved. Missing evidence refuses an empty managed run; a malformed or contradictory supplied declaration beside a changed tree is a correctable completion-evidence finding under the existing revision budget, and malformed supplied evidence beside an unchanged tree still refuses. A dirty snapshot cannot be waived by a payload.")
}
func printEvidenceFields(prefix string, fields []gatecatalog.EvidenceField) {
	for _, field := range fields {
		byteLimit, itemLimit := "—", "—"
		if field.MaxBytes > 0 {
			byteLimit = fmt.Sprint(field.MaxBytes)
		}
		if field.MaxItems > 0 {
			itemLimit = fmt.Sprint(field.MaxItems)
		}
		fmt.Printf("| `%s%s` | %s | %t | %s | %s |\n", prefix, field.Name, field.Type, field.Required, byteLimit, itemLimit)
	}
}

// Derive neutral wire names from the producer types, never a second JSON key list.
func neutralEvidenceFields() []string {
	type field struct {
		typ    reflect.Type
		goName string
	}
	envelope := reflect.TypeFor[coreworker.WorkflowGateInput]()
	snapshot := reflect.TypeFor[executor.WorkspaceGateSnapshot]()
	ref := reflect.TypeFor[executor.WorkspaceResultRef]()
	fields := []field{{envelope, "WorkspaceManaged"}, {envelope, "WorkspaceSnapshot"}, {envelope, "Artifact"}, {snapshot, "Managed"}, {snapshot, "Dirty"}, {snapshot, "ResultRef"}, {snapshot, "CheckoutCommonDir"}, {ref, "RepositoryCommonDir"}, {ref, "Branch"}, {ref, "BaseCommit"}, {ref, "HeadCommit"}}
	names := make([]string, len(fields))
	for i, f := range fields {
		member, ok := f.typ.FieldByName(f.goName)
		if !ok {
			fail("neutral evidence extraction is missing %s", f.goName)
		}
		name := strings.Split(member.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			fail("neutral evidence extraction is degenerate: %s", f.goName)
		}
		names[i] = name
	}
	return names
}
