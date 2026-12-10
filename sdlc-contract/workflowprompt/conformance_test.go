package workflowprompt

import (
	"crypto/sha256"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

type recorder struct {
	messages []string
	ran      []string
}

func (*recorder) Helper() {}
func (r *recorder) Run(id string, f func(ConformanceT)) bool {
	r.ran = append(r.ran, id)
	before := len(r.messages)
	f(r)
	return before == len(r.messages)
}
func (r *recorder) Errorf(f string, a ...any) { r.messages = append(r.messages, fmt.Sprintf(f, a...)) }
func (r *recorder) Fatalf(f string, a ...any) { r.Errorf(f, a...) }

type adapterFunc func(ConformanceT, Scenario) Observation

func (f adapterFunc) Observe(t ConformanceT, s Scenario) Observation { return f(t, s) }

// This replay tests the driver, not a provider implementation.
func replay(_ ConformanceT, s Scenario) Observation {
	for _, r := range table() {
		if reflectScenario(r.Scenario, s) {
			out := Observation{}
			for range r.want.deliveries {
				out.Instructions = append(out.Instructions, strings.ReplaceAll(expected(r), "{task_id}", s.TaskID))
			}
			return out
		}
	}
	panic("unknown fixture")
}
func reflectScenario(a, b Scenario) bool { return reflect.DeepEqual(a, b) }
func TestConformanceDriverControls(t *testing.T) {
	r := &recorder{}
	got := RunConformance(r, adapterFunc(replay))
	if len(r.messages) > 0 || len(got) != len(CaseIDs()) {
		t.Fatalf("passing driver control: %v", r.messages)
	}
	for _, id := range CaseIDs() {
		if !contains(r.ran, id) {
			t.Errorf("case %s not executed", id)
		}
	}
	for _, tc := range []struct {
		name     string
		a        Adapter
		rows     []tableRow
		required []string
		message  string
	}{
		{"nil", nil, table(), CaseIDs(), "adapter is nil"},
		{"typed-nil", adapterFunc(nil), table(), CaseIDs(), "adapter is nil"},
		{"empty-table", adapterFunc(replay), nil, CaseIDs(), "table is empty"},
		{"missing-case", adapterFunc(replay), table()[1:], CaseIDs(), "all-supported/needs_design was never executed"},
		{"duplicate", adapterFunc(replay), append(table(), table()[0]), CaseIDs(), "duplicate case ID"},
		{"empty-observation", adapterFunc(func(ConformanceT, Scenario) Observation { return Observation{} }), table(), CaseIDs(), "delivered 0 prompts"},
		{"empty-text", adapterFunc(func(ConformanceT, Scenario) Observation { return Observation{Instructions: []string{""}} }), table(), CaseIDs(), "empty delivered observation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recorder{}
			runCases(r, tc.a, tc.rows, tc.required)
			if !strings.Contains(strings.Join(r.messages, "\n"), tc.message) {
				t.Fatalf("control did not fail with %q: %v", tc.message, r.messages)
			}
		})
	}
}
func TestConformanceRejectsUnsupportedBodyDespiteSelectedIDs(t *testing.T) {
	r := &recorder{}
	RunConformance(r, adapterFunc(func(t ConformanceT, s Scenario) Observation {
		got := replay(t, s)
		if s.State == "in_progress" && !s.Managed {
			got.Instructions = []string{golden("implementation-supported")}
			got.SelectedIDs = []string{"safe-neutral"}
		}
		return got
	}))
	want := "case no-features/in_progress: unsupported instruction no-change"
	if !strings.Contains(strings.Join(r.messages, "\n"), want) {
		t.Fatalf("AC4 negative adapter not rejected: %v", r.messages)
	}
	t.Log(want)
}
func TestCasesAreIndependentInputs(t *testing.T) {
	a := Cases()
	a[0].Scenario.ProviderCapabilities["daemon"][0] = "mutated"
	if Cases()[0].Scenario.ProviderCapabilities["daemon"][0] != Attestation {
		t.Fatal("Cases shares mutable inputs")
	}
}

func TestGoldenFixtureHashes(t *testing.T) {
	for name, want := range map[string]string{
		"independent-review":       "4c5710611543329dcb2eb75eb0acafbbbc6f0b6401953e7671672d0fc11a21d0",
		"design-supported":         "aea222d58d35b8559615c31e4112daaceb275c9237dbb0bcfc01ec47b5515bd1",
		"implementation-supported": "d888da969b1494ac7c4ea2842ab430e2dd01c501a01144052e2b6ba9edbc96d5",
		"design-neutral":           "c461a78de7f7ee1a763fed665b713ae9bd2e0915e2e26338dfa289901122209b",
		"implementation-neutral":   "26bcdfad4e5bd0c2f7b628b637bb36f2204ef6a2ca58b02076aa01a919353f3d",
	} {
		got := fmt.Sprintf("%x", sha256.Sum256([]byte(golden(name))))
		if got != want {
			t.Errorf("frozen golden %s hash %s, want %s", name, got, want)
		}
		t.Logf("%s SHA256 %s", name, got)
	}
}

// The contract documents the provider-neutral rule delivered by the stock prompt.
// Provider adapters separately check that prompt against their actual parser.
func TestNoChangeCapabilityDocumentationMatchesPrompt(t *testing.T) {
	raw, err := os.ReadFile("../workflows/prompt-capabilities.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	if strings.Contains(doc, "plugins/") {
		t.Error("capability documentation depends on a concrete plugin's source layout")
	}
	prompt := golden("implementation-supported")
	start := strings.Index(prompt, "Use exactly one block")
	end := strings.Index(prompt, "Supply nonblank")
	if start < 0 || end <= start {
		t.Fatal("supported prompt has no complete block-format instruction")
	}
	normalize := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	if !strings.Contains(normalize(doc), normalize(prompt[start:end])) {
		t.Error("capability documentation omits the stock prompt's exact block-format requirement")
	}
}
