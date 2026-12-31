//go:build darwin || linux

package adhocorch

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func aoEnableArtifactProbe(t *testing.T, f aoFixture) {
	t.Helper()
	// The private clone deliberately inherits no source hooks. Supply the
	// real hook only to the artifact commit probe in the fake engine.
	hooks := filepath.Join(f.witness, "hooks")
	source := filepath.Join(e2eutil.FindRepoRoot(), ".githooks", "pre-commit")
	aoWrite(t, filepath.Join(hooks, "pre-commit"), aoReadFile(t, source), 0700)
	aoWrite(t, filepath.Join(f.witness, "probe-additions"), "", 0600)
}

func aoCheckPublication(t *testing.T, state aoRunState, id, content string) {
	t.Helper()
	for _, section := range aoSections() {
		want := "Fixture design section " + section + " records"
		switch section {
		case "proposed_solution":
			want = "The fixture delivers its result on a retained local branch."
		case "implementation_plan":
			want = "Append the result file and commit it on the current branch."
		}
		_, rest, opened := strings.Cut(content, "<"+section+">")
		body, _, closed := strings.Cut(rest, "</"+section+">")
		if !opened || !closed || !strings.Contains(body, want) {
			t.Errorf("stored design section %s missing %q", section, want)
		}
	}
	visits := aoVisits(t, state)
	output := func(stage string) executor.ArtifactStageOutput {
		t.Helper()
		visit := visits[stage]
		var out struct{ Data executor.ArtifactStageOutput }
		if err := json.Unmarshal([]byte(visit.Output.Content), &out); err != nil || visit.Status != "complete" {
			t.Fatalf("%s output: status=%q err=%v", stage, visit.Status, err)
		}
		return out.Data
	}
	author := output("needs_design").Receipt
	review := output("design_ready")
	if id == "" || author.StoredRef != id || author.Revision == "" || author.Receipt == "" ||
		review.Receipt.Review != "approved" || len(review.Inputs) != 1 {
		t.Fatal("missing publication or independent approval for stored design")
	}
	input := review.Inputs[0]
	if input.StoredRef != id || input.Revision != author.Revision || input.Receipt != author.Receipt {
		t.Fatal("review input did not pin the published design and structural receipt")
	}
}

func aoCheckLeaseHistory(t *testing.T, f aoFixture, base, head string) {
	t.Helper()
	// Compare trees independently of the hook's staged diff. A later deletion
	// must not hide an earlier addition.
	paths := func(commit string) map[string]bool {
		t.Helper()
		files := aoGitOK(t, f.root, "ls-tree", "-r", "-z", "--name-only", commit, "--", ".weft/")
		set := make(map[string]bool)
		for name := range strings.SplitSeq(files, "\x00") {
			if name != "" {
				set[name] = true
			}
		}
		return set
	}
	previous := paths(base)
	for _, commit := range strings.Fields(aoGitOK(t, f.root, "rev-list", "--reverse", base+".."+head)) {
		current := paths(commit)
		for file := range current {
			if !previous[file] {
				t.Errorf("lease commit %s added %s", commit, file)
			}
		}
		previous = current
	}
	if got := aoGitOK(t, f.root, "show", head+":ao-result.txt"); got != "base\nad hoc orchestration result" {
		t.Errorf("unexpected implementation result %q", got)
	}
	witness := func(name string) string {
		return strings.TrimSpace(aoReadFile(t, filepath.Join(f.witness, name)))
	}
	if witness("add-result") != "refused" || witness("before-add") != base || witness("after-add") != base {
		t.Errorf("artifact commit was not refused at the base: %s", witness("attempt"))
	}
	design, review, implement := aoStages(t, f.witnesses(t))
	for _, stage := range []aoWitness{design, review, implement} {
		for _, rule := range []string{
			"Never stage or force-add new paths under the repository's .weft/",
			"Edits and deletions of tracked files there are allowed",
			"finish an artifact-only turn without a commit",
		} {
			if !strings.Contains(stage.Prompt, rule) {
				t.Errorf("invocation %s missing %q", stage, rule)
			}
		}
	}
	if !strings.Contains(implement.Prompt, "Commit your changes locally on the current branch; do not push.") {
		t.Error("implementation lost local commit guidance")
	}
}
