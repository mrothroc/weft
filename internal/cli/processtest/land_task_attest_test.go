//go:build darwin || linux

package processtest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/landqueue"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func (f *landFixture) transcript(out any, args ...string) {
	f.t.Helper()
	result := f.cliFrom(f.root, args...)
	f.t.Logf("%s %q (exit %d)\nstdout: %s\nstderr: %s", landCLIHost(f.t), args, result.ExitCode, result.Stdout, result.Stderr)
	if result.ExitCode != 0 || result.Err != nil {
		f.t.Fatalf("host failed: %v", result.Err)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(result.Stdout), out); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *landFixture) completion(item landqueue.Item) string {
	f.t.Helper()
	task := f.deliveries[item.Key]
	var got struct {
		Status    string `json:"status"`
		Completed string `json:"completed_at"`
		Claim     string `json:"claimed_by"`
		Lock      string `json:"locked_by"`
		Run       struct {
			ID   string `json:"run_id"`
			Ref  string `json:"result_branch"`
			Base string `json:"result_base_commit"`
			Head string `json:"result_head_commit"`
		} `json:"completed_by_run"`
	}
	f.transcript(&got, "tasks", "get", "--task-id", task, "--output-format", "json")
	if got.Status != "completed" || got.Completed == "" || got.Claim != "" || got.Lock != "" || got.Run.ID != item.Run.ID || got.Run.Ref != item.Source.Ref || got.Run.Base != f.base || got.Run.Head != item.Source.HeadOID {
		f.t.Fatalf("wrong completion: %+v", got)
	}
	var history struct {
		Rows []struct {
			To    string `json:"new_status"`
			Actor string `json:"changed_by"`
		} `json:"history"`
	}
	f.transcript(&history, "tasks", "list_status_history", "--task-id", task, "--output-format", "json")
	count := 0
	for _, r := range history.Rows {
		if r.To == "completed" {
			count++
			if r.Actor != landFixtureActor {
				f.t.Fatal("wrong completing actor", r)
			}
		}
	}
	if count != 1 || history.Rows[0].To != "completed" {
		f.t.Fatal("expected one current completion", history)
	}
	return got.Completed
}

// The normal test makes a labeled fixture judgment. The acceptance run
// waits for an independent reviewer's acknowledgment of each fresh digest.
func (f *landFixture) judgment(key, digest string) []string {
	f.t.Helper()
	dir := os.Getenv("LAND_REVIEW_DIR")
	if dir == "" {
		return []string{"--reviewer-kind", "human", "--reviewer-id", "fixture-reader", "--summary", "Automated fixture judgment on the single added file " + key}
	}
	file := filepath.Join(dir, key+".json")
	f.t.Logf("Review the diff above and supply %s for input %s", file, digest)
	deadline := time.After(4 * time.Minute)
	for {
		raw, err := os.ReadFile(file)
		if err == nil {
			var v struct {
				Input    string `json:"input_id"`
				Reviewer string `json:"reviewer_id"`
				Kind     string `json:"reviewer_kind"`
				Model    string `json:"model"`
				Verdict  string `json:"disposition"`
				Summary  string `json:"summary"`
			}
			if err := json.Unmarshal(raw, &v); err != nil || v.Input != digest || v.Verdict != "approved" {
				f.t.Fatalf("no matching independent approval in %s", file)
			}
			args := []string{"--reviewer-kind", v.Kind, "--reviewer-id", v.Reviewer, "--summary", v.Summary}
			if v.Model != "" {
				args = append(args, "--model", v.Model)
			}
			return args
		}
		if !os.IsNotExist(err) {
			f.t.Fatal(err)
		}
		select {
		case <-f.t.Context().Done():
			f.t.Fatal("review cancelled")
		case <-deadline:
			f.t.Fatal("review timed out")
		case <-time.After(time.Second):
		}
	}
}

func (f *landFixture) attestResult(item *landqueue.Item) {
	f.t.Helper()
	task := f.deliveries[item.Key]
	f.git("checkout", "-q", "--detach", item.Source.HeadOID)
	defer f.git("checkout", "-q", "operator")
	var pass struct {
		ID                 string `json:"review_result_id"`
		Input              string `json:"input_id"`
		Base, Head, Status string
		Files              []struct {
			Path, SHA256 string
			Bytes        int
		}
	}
	f.transcript(&pass, "code", "review", "--task-id", task, "--root", f.root, "--base-ref", f.base, "--guidance", "Review the complete retained result")
	diff := f.git("diff", "--no-renames", f.base, item.Source.HeadOID, "--")
	f.t.Logf("%s %s..%s\n%s", item.Key, f.base, item.Source.HeadOID, diff)
	content := item.Key + "\n"
	if pass.ID == "" || pass.Input == "" || pass.Status != "approved" || pass.Base != f.base || pass.Head != item.Source.HeadOID || len(pass.Files) != 1 || pass.Files[0].Path != item.Key || pass.Files[0].Bytes != len(content) || pass.Files[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(content))) {
		f.t.Fatalf("unexpected static coverage: %+v", pass)
	}
	args := []string{"code", "attest_task", "--task-id", task, "--static-review-id", pass.ID, "--input-id", pass.Input, "--run-id", item.Run.ID, "--disposition", "approved"}
	if item.Key == "alpha" {
		self := append(args, "--reviewer-id", landFixtureActor, "--reviewer-kind", "agent", "--model", "fixture-model", "--summary", "Fixture self-review of alpha")
		result := f.cliFrom(f.root, self...)
		f.t.Logf("%s %q (exit %d)\nstdout: %s\nstderr: %s", landCLIHost(f.t), self, result.ExitCode, result.Stdout, result.Stderr)
		const rule = "reviewer_is_run_actor"
		var refusal transport.ProtocolError
		if err := json.NewDecoder(strings.NewReader(result.Stderr)).Decode(&refusal); err != nil || result.ExitCode <= 0 ||
			refusal.Code != transport.ProtocolCodeForbidden || refusal.Details["rule"] != rule {
			f.t.Fatalf("expected nonzero exit with FORBIDDEN %s, got %+v (decode error: %v)", rule, refusal, err)
		}
		f.t.Logf("contrast: self-attestation by the run's completing actor refused: %s", rule)
	}
	var issued struct {
		ID         string `json:"review_result_id"`
		Task       string `json:"task_id"`
		Verdict    string `json:"verdict"`
		Idempotent bool   `json:"idempotent"`
	}
	f.transcript(&issued, append(args, f.judgment(item.Key, pass.Input)...)...)
	if item.Key == "alpha" && issued.Idempotent {
		f.t.Fatal("expected a fresh approval after the refused self-attestation")
	}
	if issued.ID == "" || issued.ID == pass.ID || issued.Task != task || issued.Verdict != "approved" {
		f.t.Fatal("missing independent approval", issued)
	}
	item.ReviewRef = issued.ID
	item.OwnerInput = f.evidenceJSON(map[string]string{"task_id": issued.Task, "review_ref": issued.ID})
}

func TestLandTwoAttestedResults(t *testing.T) {
	f := newLandFixture(t, "attested")
	f.transcript(nil, "--version")
	epochs := map[string]string{}
	for i := range f.items {
		item := &f.items[i]
		epochs[item.Key] = f.completion(*item)
		f.attestResult(item)
	}
	f.writeManifest()
	t.Logf("ordered queue %s: %s", f.manifest, f.evidenceJSON(f.items))
	var report landqueue.Report
	f.transcript(&report, "land", "--root", f.root, "--queue", f.manifest)
	if report.Outcome != landqueue.AllLanded || report.Exit != 0 || len(report.Items) != 2 || report.GitProvider != "weft-local" || report.VerificationProvider != "weft-local" {
		t.Fatalf("incomplete queue: %+v", report)
	}
	layout, err := (runtimepath.Inputs{Home: f.home, TempDir: f.dir}).Layout()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.OpenRoot(layout.Landing())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	journal, err := landqueue.Load(dir, report.QueueID, f.root)
	if err != nil || len(journal.Items) != 2 {
		t.Fatalf("read journal: %v", err)
	}
	parent := f.initial
	for i, key := range []string{"alpha", "beta"} {
		result, item, entry := report.Items[i], f.items[i], journal.Items[i]
		task := f.deliveries[key]
		if result.Key != key || result.State != "landed" || !result.Released || result.Settlement == nil || result.Settlement.Disposition != "applied" || result.Settlement.Task != task || result.Settlement.Reference == "" {
			t.Fatalf("unsettled %s: %+v", key, result)
		}
		if !entry.Confirmed || entry.Operation == "" || entry.Verification == nil || entry.Verification.Digest == "" || entry.Admission.ReviewReference != item.ReviewRef {
			t.Fatalf("missing journal evidence for %s", key)
		}
		tree := cliFixtureGit(t, f.target, "rev-parse", result.AppliedCommit+"^{tree}")
		t.Logf("%s operation=%s verified=%s observed=%s target=%s", key, entry.Operation, result.VerifiedTree, result.ObservedTree, tree)
		if tree == "" || tree != result.VerifiedTree || tree != result.ObservedTree {
			t.Fatalf("tree mismatch for %s", key)
		}
		cliFixtureGit(t, f.target, "merge-base", "--is-ancestor", parent, result.AppliedCommit)
		parent = result.AppliedCommit
		paths := "alpha\ntarget-only"
		if i == 1 {
			paths = "alpha\nbeta\ntarget-only"
		}
		if got := cliFixtureGit(t, f.target, "ls-tree", "--name-only", parent, "--", "alpha", "beta", "target-only"); got != paths {
			t.Fatalf("wrong tree paths: %q", got)
		}
		if f.completion(item) != epochs[key] {
			t.Fatal("completion replaced", key)
		}
		var logs []struct {
			ID, Summary string
			Event       string `json:"event_type"`
		}
		f.transcript(&logs, "tasks", "list_work_logs", "--task-id", task, "--output-format", "json")
		count := 0
		for _, row := range logs {
			if !strings.Contains(row.Summary, entry.Operation) {
				continue
			}
			count++
			if row.Event != "progress" || row.ID != result.Settlement.Reference {
				t.Fatal("wrong audit", row)
			}
			for _, fact := range []string{result.AppliedCommit, tree, entry.Verification.Digest, item.ReviewRef, item.Run.ID, entry.Admission.Reference} {
				if fact == "" || !strings.Contains(row.Summary, fact) {
					t.Fatalf("audit lacks %q: %s", fact, row.Summary)
				}
			}
		}
		if count != 1 {
			t.Fatalf("want one audit for %s, got %d", key, count)
		}
	}
	if f.targetOID() != parent {
		t.Fatal("target tip differs from second result")
	}
	f.assertClean()
}
