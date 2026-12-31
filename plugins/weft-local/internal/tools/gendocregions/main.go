// Command gendocregions prints deterministic text from runtime catalogs.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli/recoverbindingflags"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundlecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// acceptedOnUnavailable is replaceable by re-exec tests without exposing mutable runtime policy.
var acceptedOnUnavailable = process.AcceptedOnUnavailable

func main() {
	if len(os.Args) != 2 {
		fail("usage: gendocregions <verdict-severity|git-minimum|gate-table|bundle-section-table|gate-overview|run-evidence|gate-binding-policy|gate-policy-sentence|gate-policy-example|plugin-env-allowlist|release-planning-size|recover-binding-flags|daemon-methods|engine-omega|skill-list-reference>")
	}
	switch os.Args[1] {
	case "verdict-severity":
		if len(review.OrderedSeverities) == 0 {
			fail("empty finding severity table")
		}
		fmt.Printf("Use one of %s for severity.\n", strings.Join(review.OrderedSeverities, ", "))
	case "git-minimum":
		fmt.Printf("Supported minimum: Git %s, for all of weft.\n", gitcompat.MinimumVersion)
		fmt.Println("Managed workspaces, engine launch and workspace binding depend on Git 2.31–2.36 features and refuse older Git with a typed error. Other paths may happen to work on older Git but are unsupported.")
	case "release-planning-size":
		fmt.Printf("Aim for fewer than %d tasks per release. Weft-local plan review reports an advisory for rosters at or above that threshold.\n", plan.ReleaseSizeAdvisoryThreshold)
	case "gate-binding-policy":
		printGateBindingPolicy()
	case "gate-policy-sentence":
		fmt.Println(gatePolicySentence())
	case "gate-policy-example":
		fmt.Println(gatePolicyExample())
	case "run-evidence":
		requireGates()
		printRunEvidence()
	case "gate-table":
		requireGates()
		printGateTable()
	case "gate-overview":
		requireGates()
		printGateOverview()
	case "bundle-section-table":
		if len(bundlecatalog.Sections) == 0 {
			fail("bundle section catalog is empty")
		}
		printBundleSectionTable()
	case "plugin-env-allowlist":
		printPluginEnvAllowlist(plugin.PluginEnvAllowlist)
	case "recover-binding-flags":
		printRecoverBindingFlags(recoverbindingflags.Flags)
	case "engine-omega":
		empty, err := json.Marshal(daemonproto.OmegaScore{})
		if err != nil || len(empty) <= 2 {
			fail("empty omega schema")
		}
		fmt.Printf("Weft-local defaults to the last %d days. A score is stable at %d or more usable rejections. The default escalation threshold is %g.\n\nAn engine with no matching verdicts has this value before any selector echoes.\n\n`%s`\n", service.OmegaWindow/(24*time.Hour), service.OmegaMinimumSamples, worker.DefaultOmegaEscalationThreshold, empty)
	case "daemon-methods":
		if err := writeDaemonMethods(os.Stdout, registeredDaemonMethods); err != nil {
			fail("%s", err)
		}
	case "skill-list-reference":
		printSkillListReference()
	default:
		fail("unknown region %q", os.Args[1])
	}
}

func requireGates() {
	if err := gatecatalog.Validate(); err != nil {
		fail("%s", err)
	}
	requireRunEvidence()
}

func printGateTable() {
	fmt.Println("| Gate | Type | Purpose |")
	fmt.Println("|---|---|---|")
	for _, entry := range gatecatalog.Entries {
		fmt.Printf("| `%s` | %s | %s |\n", entry.Name, entry.Type, entry.Purpose)
	}
	fmt.Println()
	printWorkerContexts()
	fmt.Println("`script_runner` output contract: " + gatecatalog.ScriptOutputContract)
}

func printGateOverview() {
	fmt.Println("Plugin-owned implementations are selected by name; a custom `.weft/process.yaml` declares an empty gate mapping and binds it to a transition:")
	fmt.Printf("\n```yaml\ngates:\n  %s: {}\ngate_bindings:\n  - transition: {from: running, to: completed}\n    gate: %s\n    auto: true\n```\n\n", gatecatalog.Verification, gatecatalog.Verification)
	fmt.Println("The weft-local direct gate protocol advertises:")
	fmt.Println()
	fmt.Println("| Gate | Type | Purpose | Evidence contract |")
	fmt.Println("|---|---|---|---|")
	for _, entry := range gatecatalog.Entries {
		fmt.Printf("| `%s` | %s | %s | %s |\n", entry.Name, entry.Type, entry.Purpose, entry.EvidenceHelp)
	}
	printWorkerContexts()
}

func printWorkerContexts() {
	fmt.Println()
	fmt.Println("Worker input compatibility (not a guarantee of PASS):")
	fmt.Println()
	for _, entry := range gatecatalog.Entries {
		if entry.WorkerContext.BindingValidation {
			fmt.Printf("- `%s` requires a validated binding with `script_path` and optional `args`. A bare binding is refused.\n", entry.Name)
		} else if entry.WorkerContext.Supported {
			fmt.Printf("- `%s`: supports standard worker context.\n", entry.Name)
		} else {
			fmt.Printf("- `%s`: refused on selected worker-path bindings: %s.\n", entry.Name, entry.WorkerContext.Reason)
		}
	}
}

func printBundleSectionTable() {
	fmt.Println("| Section | Status | Host behavior |")
	fmt.Println("|---|---|---|")
	for _, section := range bundlecatalog.Sections {
		fmt.Printf("| `bundle.%s` | %s | %s |\n", section.Name, section.Status, section.Behavior)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "gendocregions: "+format+"\n", args...)
	os.Exit(2)
}

func gatePolicyValues() string {
	values := acceptedOnUnavailable()
	if len(values) == 0 {
		fail("on_unavailable accepted set is empty")
	}
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			fail("on_unavailable accepted set contains a blank value")
		}
		if seen[value] {
			fail("on_unavailable accepted set contains duplicate %q", value)
		}
		seen[value] = true
	}
	if !seen[process.DefaultOnUnavailable] {
		fail("on_unavailable default %q is not in the accepted set", process.DefaultOnUnavailable)
	}
	return strings.Join(values, " | ")
}

func gatePolicySentence() string {
	return fmt.Sprintf("`on_unavailable` accepts exactly `%s`; absent means `%s`.", gatePolicyValues(), process.DefaultOnUnavailable)
}

func gatePolicyExample() string {
	return fmt.Sprintf("```yaml\n"+`gate_bindings:
  - transition: {from: running, to: completed}
    gate: verification            # must resolve statically, or carry allow_unresolved
    auto: true                    # refuse the direct transition; the runner must evaluate the gate
    on_unavailable: %s      # default; %s
  - transition: {from: running, to: completed}
    gate: llm_review
    allow_unresolved: "served by a review provider this project has not installed yet"
    auto: true

gates:
  verification: {}                # names only at tier 1
  llm_review: {}
`+"```", process.DefaultOnUnavailable, gatePolicyValues())
}

func printGateBindingPolicy() {
	sentence := gatePolicySentence()
	fmt.Printf("On `gate_bindings`, `allow_unresolved: \"<reason>\"` requires %s\n", process.AllowUnresolvedRequirement)
	fmt.Println("and permits a name missing from static inventory without implementing the gate.")
	fmt.Println(sentence)
	fmt.Println("Any other value (blank, null, non-string, or unknown) is a parse error.")
}

// printPluginEnvAllowlist renders the ambient keys a plugin child inherits under
// enforce mode, in the order PluginEnvAllowlist keeps them.
func printSkillListReference() {
	fmt.Println("`weft skill list` prints every managed skill shipped by the active plugins,")
	fmt.Println("one row per skill with its plugin id, stem, source (`<plugin>/<id>`) and the")
	fmt.Println("weft-managed header's content hash. `weft skill list --output-format json`")
	fmt.Println("emits the same rows as a JSON array with keys `plugin`, `stem`, `source` and")
	fmt.Println("`hash`.")
}

func printPluginEnvAllowlist(keys []string) {
	if len(keys) == 0 {
		fail("plugin env allowlist is empty")
	}
	quoted := make([]string, len(keys))
	for i, k := range keys {
		if strings.TrimSpace(k) == "" {
			fail("plugin env allowlist has an empty key")
		}
		quoted[i] = "`" + k + "`"
	}
	fmt.Println(strings.Join(quoted, ", ") + ".")
}

func printRecoverBindingFlags(flags []recoverbindingflags.Flag) {
	if len(flags) == 0 {
		fail("recover-binding flag list is empty")
	}
	fmt.Println("| Flag | Required | Meaning |")
	fmt.Println("|---|---|---|")
	for _, flag := range flags {
		name, required := "`--"+flag.Name+" <value>`", "no"
		if flag.Bool {
			name = "`--" + flag.Name + "`"
		}
		if flag.Required {
			required = "yes"
		}
		fmt.Printf("| %s | %s | %s |\n", name, required, flag.Usage)
	}
}
