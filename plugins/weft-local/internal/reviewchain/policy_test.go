package reviewchain

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// walkthroughPolicy loads the valid YAML from the approved design's primary
// walkthrough. Every parser acceptance test uses it unchanged.
func walkthroughPolicy(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "weft-review.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestParsePolicyWalkthrough(t *testing.T) {
	p, err := ParsePolicy([]byte(walkthroughPolicy(t)))
	if err != nil {
		t.Fatalf("ParsePolicy: %v", err)
	}
	if p.Version != 1 {
		t.Errorf("version = %d, want 1", p.Version)
	}
	if len(p.Reviewers) != 2 {
		t.Fatalf("reviewers = %+v, want 2", p.Reviewers)
	}
	static, command := p.Reviewers[0], p.Reviewers[1]
	if static.ID != "static" || static.Kind != KindStatic {
		t.Errorf("static = %+v", static)
	}
	if command.ID != "codex" || command.Kind != KindCommand {
		t.Errorf("command = %+v", command)
	}
	if command.Provider != (Provider{PluginID: "command-reviewer", DiscoverySource: "user", Component: "command_review"}) {
		t.Errorf("provider = %+v", command.Provider)
	}
	if command.ScriptPath != "codex-review" || command.ReviewerID != "codex-reviewer" || command.Model != "review-model" {
		t.Errorf("command fields = %+v", command)
	}
	if len(command.Args) != 0 {
		t.Errorf("args = %#v, want empty", command.Args)
	}
	if len(p.Required) != 2 || p.Required[0] != "codex" || p.Required[1] != "static" {
		t.Errorf("required = %v, want sorted [codex static]", p.Required)
	}
	if len(p.ImplementerModels) != 1 || p.ImplementerModels[0] != "author-model" {
		t.Errorf("implementer_models = %v", p.ImplementerModels)
	}
}

func TestDefaultPolicy(t *testing.T) {
	checkDefaultPolicy(t, DefaultPolicy())
}

func checkDefaultPolicy(t *testing.T, p Policy) {
	t.Helper()
	want := []ReviewerSpec{{ID: "static", Kind: "static"}, {ID: "attest", Kind: "attest"}}
	if p.Version != 1 || !reflect.DeepEqual(p.Reviewers, want) || !slices.Equal(p.Required, []string{"static"}) {
		t.Fatalf("unexpected default: %+v", p)
	}
	const digest = "d050e4116f8ad32076a92f0f5dc8e76f2fcbd50fc601ee0fee1d7f9c2f4befe9"
	if got, err := p.Digest(); err != nil || got != digest {
		t.Fatalf("default digest = %q, %v, want %s", got, err, digest)
	}
}

func TestDefaultPolicyRuleRejectsAlteredDefault(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Policy)
	}{
		{"version", func(p *Policy) { p.Version++ }},
		{"missing attest", func(p *Policy) { p.Reviewers = p.Reviewers[:1] }},
		{"order", func(p *Policy) { slices.Reverse(p.Reviewers) }},
		{"id", func(p *Policy) { p.Reviewers[0].ID = "other" }},
		{"kind", func(p *Policy) { p.Reviewers[1].Kind = KindCommand }},
		{"required judge", func(p *Policy) { p.Required = []string{"attest", "static"} }},
		{"wrong required", func(p *Policy) { p.Required = []string{"attest"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultPolicy()
			tc.change(&p)
			if _, err := p.Digest(); err == nil {
				t.Fatalf("hashed altered default: %+v", p)
			}
		})
	}
}

func TestParsePolicyRejections(t *testing.T) {
	valid := walkthroughPolicy(t)
	base := func(mutate func(string) string) string { return mutate(valid) }
	for _, tc := range []struct {
		name string
		doc  string
	}{
		{"alias", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    kind: command\n    provider: &p {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    args: []\n    reviewer_id: codex-reviewer\n    model: review-model\n  - id: other\n    kind: command\n    provider: *p\n    script_path: codex-review\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [static, codex]\n"},
		{"anchor", "version: &v 1\nreviewers:\n  - id: static\n    kind: static\nrequired: [static]\n"},
		{"merge", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    <<: {kind: command}\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [static, codex]\n"},
		{"unknown root key", base(func(s string) string { return s + "extra: 1\n" })},
		{"duplicate key", "version: 1\nversion: 1\nreviewers:\n  - id: static\n    kind: static\nrequired: [static]\n"},
		{"bad ID", base(func(s string) string { return strings.Replace(s, "id: static", "id: Static", 1) })},
		{"blank ID", base(func(s string) string { return strings.Replace(s, "id: static", "id: \"\"", 1) })},
		{"static not first", "version: 1\nreviewers:\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    reviewer_id: codex-reviewer\n    model: review-model\n  - id: static\n    kind: static\nrequired: [static, codex]\n"},
		{"static twice", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: second-static\n    kind: static\nrequired: [static, second-static]\n"},
		{"required missing static", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [codex]\n"},
		{"required no judge", "version: 1\nreviewers:\n  - id: static\n    kind: static\nrequired: [static]\n"},
		{"duplicate command", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    args: []\n    reviewer_id: codex-reviewer\n    model: review-model\n  - id: codex-two\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    args: []\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [static, codex]\n"},
		{"two attests", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: attest\n    kind: attest\n  - id: attest-two\n    kind: attest\nrequired: [static, attest, attest-two]\n"},
		{"missing command field", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [static, codex]\n"},
		{"missing command provider field", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, component: command_review}\n    script_path: codex-review\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [static, codex]\n"},
		{"unknown command key", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    reviewer_id: codex-reviewer\n    model: review-model\n    extra: 1\nrequired: [static, codex]\n"},
		{"static extra key", "version: 1\nreviewers:\n  - id: static\n    kind: static\n    script_path: nope\nrequired: [static]\n"},
		{"attest extra key", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: attest\n    kind: attest\n    model: someone\nrequired: [static, attest]\n"},
		{"version absent", "reviewers:\n  - id: static\n    kind: static\nrequired: [static]\n"},
		{"version wrong", base(func(s string) string { return strings.Replace(s, "version: 1", "version: 2", 1) })},
		{"version wrong type", base(func(s string) string { return strings.Replace(s, "version: 1", "version: \"1\"", 1) })},
		{"empty reviewers", "version: 1\nreviewers: []\nrequired: []\n"},
		{"reviewers not sequence", "version: 1\nreviewers: {}\nrequired: []\n"},
		{"required unknown id", base(func(s string) string {
			return strings.Replace(s, "required: [static, codex]", "required: [static, ghost]", 1)
		})},
		{"required duplicate", base(func(s string) string {
			return strings.Replace(s, "required: [static, codex]", "required: [static, static, codex]", 1)
		})},
		{"required not sequence", base(func(s string) string { return strings.Replace(s, "required: [static, codex]", "required: static", 1) })},
		{"args not sequence", base(func(s string) string { return strings.Replace(s, "args: []", "args: nope", 1) })},
		{"args non-string", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    args: [1]\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [static, codex]\n"},
		{"implementer_models not sequence", base(func(s string) string {
			return strings.Replace(s, "implementer_models: [author-model]", "implementer_models: author-model", 1)
		})},
		{"invalid discovery source", base(func(s string) string {
			return strings.Replace(s, "discovery_source: user", "discovery_source: somewhere", 1)
		})},
		{"attest before command", "version: 1\nreviewers:\n  - id: static\n    kind: static\n  - id: attest\n    kind: attest\n  - id: codex\n    kind: command\n    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}\n    script_path: codex-review\n    reviewer_id: codex-reviewer\n    model: review-model\nrequired: [static, codex]\n"},
		{"trailing document", valid + "---\nversion: 9\n"},
		{"empty document", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParsePolicy([]byte(tc.doc)); err == nil {
				t.Fatalf("ParsePolicy accepted invalid policy")
			}
		})
	}
}

func TestPolicyDigestStableAndSensitive(t *testing.T) {
	p, err := ParsePolicy([]byte(walkthroughPolicy(t)))
	if err != nil {
		t.Fatal(err)
	}
	first, err := p.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 64 {
		t.Fatalf("digest = %q, want 64 hex chars", first)
	}
	again, err := p.Digest()
	if err != nil || again != first {
		t.Fatalf("digest not stable: %q vs %q (%v)", first, again, err)
	}
	// A different declared policy hashes differently. Required order is a set
	// and must not change the digest; a required-member change must.
	reordered := strings.Replace(walkthroughPolicy(t), "required: [static, codex]", "required: [codex, static]", 1)
	p2, err := ParsePolicy([]byte(reordered))
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := p2.Digest(); d != first {
		t.Errorf("required order changed digest: %q vs %q", d, first)
	}
	changed := strings.Replace(walkthroughPolicy(t), "model: review-model", "model: other-model", 1)
	p3, err := ParsePolicy([]byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := p3.Digest(); d == first {
		t.Errorf("model change did not change digest")
	}
	// args is a default: absent and explicit [] must normalize identically.
	noArgs := strings.Replace(walkthroughPolicy(t), "    args: []\n", "", 1)
	p4, err := ParsePolicy([]byte(noArgs))
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := p4.Digest(); d != first {
		t.Errorf("default args changed digest: %q vs %q", d, first)
	}
}
