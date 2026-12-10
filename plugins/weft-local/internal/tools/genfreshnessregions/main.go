// Command genfreshnessregions emits deterministic Markdown for derived regions in
// docs/architecture/host-binary-staleness.md. The stale-binary-constants region
// is rendered from wefthq.dev/weft/internal/freshness, the single vocabulary
// package its producers emit from — see constants.go. The ci-triggers region
// reads .github/workflows YAML directly.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	if len(os.Args) < 2 || len(os.Args) > 3 {
		fail("usage: genfreshnessregions <stale-binary-constants|ci-triggers|workflow-visibility> [root]")
	}
	root := "."
	if len(os.Args) == 3 {
		root = os.Args[2]
	}
	switch os.Args[1] {
	case "stale-binary-constants":
		printStaleBinaryConstants()
	case "ci-triggers":
		printCITriggers(root)
	case "workflow-visibility":
		os.Exit(checkWorkflowVisibility(root))
	default:
		fail("unknown region %q", os.Args[1])
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "genfreshnessregions: "+format+"\n", args...)
	os.Exit(2)
}

// printStaleBinaryConstants renders the stale-binary-constants region from the
// vocabulary enumerators. It takes no root because it reads no source tree: the
// vocabulary package is the authority, not a set of files that happen to
// contain the constants.
func printStaleBinaryConstants() {
	section, err := staleBinaryConstantsSection()
	if err != nil {
		fail("rendering stale-binary-constants: %v", err)
	}
	fmt.Print(section)
}

// formatCheckSteps formats a sorted list of check-step commands as a Markdown
// sentence fragment, e.g. "its only check step is `make check`" for one step
// or "its check steps are `make check` and `make test`" for multiple.
func formatCheckSteps(steps []string) string {
	quoted := make([]string, len(steps))
	for i, s := range steps {
		quoted[i] = "`" + s + "`"
	}
	if len(steps) == 1 {
		return "its only check step is " + quoted[0]
	}
	return "its check steps are " + formatList(quoted)
}

// formatReleaseTriggers formats release trigger descriptions. The trigger strings
// already contain backtick-quoted values from parseReleaseWorkflow, so no extra
// quoting is applied here.
func formatReleaseTriggers(triggers []string) string {
	if len(triggers) == 1 {
		return triggers[0]
	}
	return formatList(triggers)
}

// printCITriggers reads .github/workflows/ci.yml and release.yml under root/,
// parses their trigger events and check steps, and emits a deterministic Markdown
// sentence interpolating the extracted values.
func printCITriggers(root string) {
	ciPath := filepath.Clean(root + "/.github/workflows/ci.yml")
	releasePath := filepath.Clean(root + "/.github/workflows/release.yml")

	ciTriggers, ciCheckSteps, err := parseCIWorkflow(ciPath)
	if err != nil {
		fail("parsing %s: %v", ciPath, err)
	}
	releaseTriggers, err := parseReleaseWorkflow(releasePath)
	if err != nil {
		fail("parsing %s: %v", releasePath, err)
	}
	if len(ciTriggers) == 0 {
		fail("extracted zero CI trigger events from %s", ciPath)
	}
	if len(ciCheckSteps) == 0 {
		fail("extracted zero check steps from %s", ciPath)
	}
	if len(releaseTriggers) == 0 {
		fail("extracted zero release trigger events from %s", releasePath)
	}

	// Alphabetical order is DELIBERATE, not cosmetic. The workflow jobs come from a
	// Go map, whose iteration order Go randomises, so sorting is what makes this
	// sentence byte-stable across runs. Reordering it back toward the prose or
	// declaration order in the YAML reintroduces nondeterminism: the emitted
	// region would then differ between two runs, verify --paranoid would fail, and
	// sync would flip the region between forms indefinitely. Determinism is the
	// requirement; the alphabetical reading is its consequence.
	// Format deterministically: sorted triggers, canonical connectors.
	sort.Strings(ciTriggers)
	sort.Strings(releaseTriggers)

	// Format check steps: sorted and backtick-quoted.
	ciCheckStepStr := formatCheckSteps(ciCheckSteps)

	// Format release triggers: backtick-quoted tag patterns.
	releaseTriggerStr := formatReleaseTriggers(releaseTriggers)

	fmt.Printf("`.github/workflows/ci.yml` runs on %s, and %s. `.github/workflows/release.yml` publishes a host binary only on %s.\n",
		strings.Join(ciTriggers, " and "),
		ciCheckStepStr,
		releaseTriggerStr,
	)
}
