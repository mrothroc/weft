package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/plugin/bundlecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/plan"
)

func TestEmptyCatalogFails(t *testing.T) {
	if sub := os.Getenv("WEFT_TEST_EMPTY_CATALOG"); sub != "" {
		gatecatalog.Entries = nil
		bundlecatalog.Sections = nil
		os.Args = []string{"gendocregions", sub}
		main()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"gate-table", "bundle-section-table", "gate-overview"} {
		t.Run(sub, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestEmptyCatalogFails$")
			cmd.Env = append(os.Environ(), "WEFT_TEST_EMPTY_CATALOG="+sub)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err == nil {
				t.Fatal("empty catalog succeeded")
			}
			if !strings.Contains(stderr.String(), "catalog is empty") {
				t.Fatalf("stderr: %s", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("partial output: %s", stdout.String())
			}
		})
	}
}

func TestBindingPolicyRegions(t *testing.T) {
	original := acceptedOnUnavailable
	defer func() { acceptedOnUnavailable = original }()
	for _, extra := range []string{"", "extra"} {
		values := process.AcceptedOnUnavailable()
		if extra != "" {
			values = append(values, extra)
			acceptedOnUnavailable = func() []string { return values }
		}
		list := strings.Join(values, " | ")
		want := fmt.Sprintf("`on_unavailable` accepts exactly `%s`; absent means `%s`.", list, process.DefaultOnUnavailable)
		if got := gatePolicySentence(); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		body := gatePolicyExample()
		snippet, ok := strings.CutPrefix(body, "```yaml\n")
		snippet, closed := strings.CutSuffix(snippet, "```")
		if !ok || !closed || !strings.Contains(snippet, "# default; "+list+"\n") {
			t.Fatalf("bad example: %s", body)
		}
		var doc struct {
			Bindings []map[string]any `yaml:"gate_bindings"`
		}
		if err := yaml.Unmarshal([]byte(snippet), &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Bindings) != 2 || doc.Bindings[0]["on_unavailable"] != process.DefaultOnUnavailable {
			t.Fatalf("bad bindings: %v", doc.Bindings)
		}
		if _, set := doc.Bindings[1]["on_unavailable"]; set {
			t.Fatal("second binding must exercise omission")
		}
	}
}

func TestDegenerateBindingPolicyFails(t *testing.T) {
	if scenario := os.Getenv("WEFT_TEST_BINDING_POLICY"); scenario != "" {
		original := acceptedOnUnavailable()
		acceptedOnUnavailable = func() []string {
			switch scenario {
			case "empty":
				return nil
			case "missing-default":
				return []string{"not-the-default"}
			case "duplicate":
				return append(original, original[0])
			case "blank":
				return append(original, " ")
			}
			panic("unknown test scenario")
		}
		os.Args = []string{"gendocregions", os.Getenv("WEFT_TEST_POLICY_MODE")}
		main()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"gate-binding-policy", "gate-policy-sentence", "gate-policy-example"} {
		for scenario, diagnostic := range map[string]string{
			"empty":           "accepted set is empty",
			"missing-default": "is not in the accepted set",
			"duplicate":       "contains duplicate",
			"blank":           "contains a blank value",
		} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				cmd := exec.Command(exe, "-test.run=^TestDegenerateBindingPolicyFails$")
				cmd.Env = append(os.Environ(), "WEFT_TEST_BINDING_POLICY="+scenario, "WEFT_TEST_POLICY_MODE="+mode)
				var stdout, stderr strings.Builder
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
					t.Fatalf("expected exit 2, got %v", err)
				}
				if !strings.Contains(stderr.String(), diagnostic) {
					t.Fatalf("stderr: %s", stderr.String())
				}
				if stdout.Len() != 0 {
					t.Fatalf("partial output: %s", stdout.String())
				}
			})
		}
	}
}

func TestGeneratedRunEvidenceContract(t *testing.T) {
	if region := os.Getenv("WEFT_TEST_RUN_EVIDENCE_REGION"); region != "" {
		requireGates()
		printRunEvidence()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, region := range []string{"run-evidence"} {
		t.Run(region, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestGeneratedRunEvidenceContract$")
			cmd.Env = append(os.Environ(), "WEFT_TEST_RUN_EVIDENCE_REGION="+region)
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("real generator failed: %v\n%s", err, raw)
			}
			output := string(raw)
			gates := gatecatalog.ProductionEvidenceGates()
			quoted := make([]string, len(gates))
			for i, name := range gates {
				quoted[i] = "`" + name + "`"
			}
			required := []string{
				"Managed run production evidence", strings.Join(quoted, ", "), gatecatalog.StandaloneVerdictLabel,
				gatecatalog.NoChangeOpen, gatecatalog.NoChangeClose,
				fmt.Sprintf("Payload version: **%d**", gatecatalog.NoChangeVersion),
				fmt.Sprintf("Encoded payload: **%d bytes**", gatecatalog.NoChangePayloadBytes),
				fmt.Sprintf("Completed stdout inspection: **%d bytes**", gatecatalog.NoChangeOutputWindowBytes),
			}
			for _, group := range []struct {
				prefix string
				fields []gatecatalog.EvidenceField
			}{{"", gatecatalog.NoChangeFields()}, {"checks[].", gatecatalog.NoChangeCheckFields()}} {
				for _, field := range group.fields {
					byteLimit, itemLimit := "—", "—"
					if field.MaxBytes > 0 {
						byteLimit = fmt.Sprint(field.MaxBytes)
					}
					if field.MaxItems > 0 {
						itemLimit = fmt.Sprint(field.MaxItems)
					}
					required = append(required, fmt.Sprintf("| `%s%s` | %s | %t | %s | %s |", group.prefix, field.Name, field.Type, field.Required, byteLimit, itemLimit))
				}
			}
			for _, fact := range required {
				if !strings.Contains(output, fact) {
					t.Errorf("generated %s omitted runtime evidence descriptor %q", region, fact)
				}
			}
		})
	}
}

func TestDegenerateEvidenceCatalogFails(t *testing.T) {
	if scenario := os.Getenv("WEFT_TEST_DEGENERATE_EVIDENCE_CATALOG"); scenario != "" {
		switch scenario {
		case "blank-name":
			gatecatalog.Entries[0].Name = " "
		case "blank-purpose":
			gatecatalog.Entries[0].Purpose = " "
		case "duplicate":
			gatecatalog.Entries = append(gatecatalog.Entries, gatecatalog.Entries[0])
		case "missing-participant":
			gatecatalog.Entries = gatecatalog.Entries[1:]
		default:
			panic("unknown scenario")
		}
		os.Args = []string{"gendocregions", os.Getenv("WEFT_TEST_EVIDENCE_CATALOG_REGION")}
		main()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, region := range []string{"gate-table", "gate-overview"} {
		for _, scenario := range []string{"blank-name", "blank-purpose", "duplicate", "missing-participant"} {
			t.Run(region+"/"+scenario, func(t *testing.T) {
				cmd := exec.Command(exe, "-test.run=^TestDegenerateEvidenceCatalogFails$")
				cmd.Env = append(os.Environ(), "WEFT_TEST_DEGENERATE_EVIDENCE_CATALOG="+scenario, "WEFT_TEST_EVIDENCE_CATALOG_REGION="+region)
				var stdout, stderr strings.Builder
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err := cmd.Run()
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
					t.Errorf("degenerate %s extraction %s succeeded or failed outside generator refusal: %v", region, scenario, err)
				}
				if stdout.Len() != 0 {
					t.Errorf("degenerate extraction produced partial success output: %s", stdout.String())
				}
				if !strings.Contains(stderr.String(), "gendocregions:") {
					t.Errorf("degenerate extraction omitted diagnostic: %s", stderr.String())
				}
			})
		}
	}
}

// A catalog consumer treats every code-formatted first cell as a gate name.
// Evidence fields belong in a separate generated region, never this catalog.
func TestGeneratedGateCatalogContainsOnlyGates(t *testing.T) {
	if region := os.Getenv("WEFT_TEST_PURE_GATE_CATALOG"); region != "" {
		os.Args = []string{"gendocregions", region}
		main()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, entry := range gatecatalog.Entries {
		want = append(want, entry.Name)
	}
	slices.Sort(want)
	for _, region := range []string{"gate-table", "gate-overview"} {
		t.Run(region, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestGeneratedGateCatalogContainsOnlyGates$")
			cmd.Env = append(os.Environ(), "WEFT_TEST_PURE_GATE_CATALOG="+region)
			raw, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("generator failed: %v\n%s", err, raw)
			}
			var got []string
			for _, line := range strings.Split(string(raw), "\n") {
				cells := strings.Split(strings.TrimSpace(line), "|")
				if len(cells) < 3 {
					continue
				}
				cell := strings.TrimSpace(cells[1])
				if strings.HasPrefix(cell, "`") && strings.HasSuffix(cell, "`") {
					got = append(got, strings.Trim(cell, "`"))
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("gate catalog contains non-gate rows: got %v, want %v", got, want)
			}
		})
	}
}

// TestDegeneratePluginEnvAllowlistFails proves an empty or blank allowlist
// fails loudly with no partial region instead of rendering an empty list.
func TestDegeneratePluginEnvAllowlistFails(t *testing.T) {
	if sub := os.Getenv("WEFT_TEST_ALLOWLIST"); sub != "" {
		if sub == "empty" {
			printPluginEnvAllowlist(nil)
		} else {
			printPluginEnvAllowlist([]string{"PATH", " "})
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for sub, want := range map[string]string{"empty": "allowlist is empty", "blank": "allowlist has an empty key"} {
		t.Run(sub, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestDegeneratePluginEnvAllowlistFails$")
			cmd.Env = append(os.Environ(), "WEFT_TEST_ALLOWLIST="+sub)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err == nil {
				t.Fatal("degenerate allowlist succeeded")
			}
			if !strings.Contains(stderr.String(), want) {
				t.Fatalf("stderr: %s", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("partial output: %s", stdout.String())
			}
		})
	}
}

func TestReleasePlanningSizeRegion(t *testing.T) {
	if os.Getenv("WEFT_TEST_RELEASE_PLANNING_SIZE") == "1" {
		os.Args = []string{"gendocregions", "release-planning-size"}
		main()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestReleasePlanningSizeRegion$")
	cmd.Env = append(os.Environ(), "WEFT_TEST_RELEASE_PLANNING_SIZE=1")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("release-planning-size generator: %v: %s", err, stderr.String())
	}
	const body = "Aim for fewer than %d tasks per release. Weft-local plan review reports an advisory for rosters at or above that threshold.\n"
	if got, want := stdout.String(), fmt.Sprintf(body, plan.ReleaseSizeAdvisoryThreshold); got != want+"PASS\n" {
		t.Fatalf("generator stdout = %q, want %q followed by test status", got, want)
	}
}
