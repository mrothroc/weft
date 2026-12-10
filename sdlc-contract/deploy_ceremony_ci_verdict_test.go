package sdlccontract

import (
	"strings"
	"testing"
)

const ciVerdictHeading = "## Build/CI verdict on the deployed commit"

// ciVerdictSection returns the served deploy contract's CI-verdict section,
// lowercased with whitespace collapsed so a hard wrap cannot hide a phrase.
func ciVerdictSection(t *testing.T) string {
	t.Helper()
	body, err := ReadDoc("release-deploy-ceremony")
	if err != nil {
		t.Fatalf("read release-deploy-ceremony: %v", err)
	}
	text := string(body)
	start := strings.Index(text, "\n"+ciVerdictHeading+"\n")
	if start < 0 {
		t.Fatalf("release-deploy-ceremony.md has no %q section", ciVerdictHeading)
	}
	section := text[start+1:]
	if end := strings.Index(section[len(ciVerdictHeading):], "\n## "); end >= 0 {
		section = section[:len(ciVerdictHeading)+end]
	}
	if green := strings.Index(text, "### Characterise the green; do not accept it"); green < 0 || green > start {
		t.Fatal("the CI-verdict section must follow the \"Characterise the green\" section it extends")
	}
	return strings.Join(strings.Fields(strings.ToLower(section)), " ")
}

// The served contract doc is the single source of truth for the exact-commit
// CI verdict; the deploy-ceremony skill points here instead of restating it.
func TestReleaseDeployCeremony_RequiresCommitBoundCIVerdict(t *testing.T) {
	section := ciVerdictSection(t)
	required := []struct{ phrase, why string }{
		{"characterise the green", "state how the requirement relates to the section it extends"},
		{"neither substitutes for the other", "a local green and a CI verdict answer different questions"},
		{"a refusal from either governs", "say which governs when the two disagree"},
		{"discover this project's ci before choosing a status command", "teach discovery before any status command"},
		{"absence of a familiar config file does not establish no ci", "file presence is not pipeline state"},
		{"ci green on main is a different claim once main has moved", "bind to the commit, with the reason"},
		{"require the returned revision to equal `deploy_commit`", "a branch or another commit cannot supply the verdict"},
		{"green on the deployed commit → proceed", "completed success is the only CI pass"},
		{"red on the deployed commit → refuse", "a failed build blocks deployment"},
		{"no verdict yet → refuse", "pending CI must not silently become green"},
		{"queued, running, pending or `working` is not a pass", "running is not \"not failing\""},
		{"cancelled or skipped required builds", "cancelled and skipped builds are no verdict"},
		{"no matching run", "configured CI without a run is no verdict"},
		{"revision mismatch", "a verdict for another revision is no verdict"},
		{"query or permission errors", "an unreadable provider is no verdict"},
		{"resolve them; do not relabel them as no ci", "inability to evaluate must not become absence of CI"},
		{"no ci discoverable → proceed with a named gap, not a ci pass", "projects without CI stay deployable with disclosure"},
		{"record `ci_not_configured` in the deploy note", "the absence must survive in the deploy record"},
		{"`release_shipped` does not read this section", "the requirement is not enforced by the gate"},
		{"not that the deploy itself succeeded", "build success is not deploy success"},
		{"generates its own copy of that skill inherits the pointer", "name the downstream surface that inherits the skill"},
		{"provider-specific deploy-ceremony skill that supplements the generic one may diverge", "name the downstream surface that may diverge"},
	}
	for _, r := range required {
		if !strings.Contains(section, r.phrase) {
			t.Errorf("CI-verdict section missing %q: %s", r.phrase, r.why)
		}
	}
}
