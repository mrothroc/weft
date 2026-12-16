package reviewer_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

func vector(t *testing.T, scope string) reviewer.Request {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + scope + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var req reviewer.Request
	if err = json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	return req
}
func wire(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func TestDecodeReleaseScope(t *testing.T) {
	for _, tc := range []struct {
		name, scope, status string
		sameCommit          bool
		tasks               []string
		accept              bool
	}{
		{"declared", "release", "C", true, []string{"t1"}, true},
		{"taskless", "release", "M", false, []string{}, true},
		{"workflow", "run", "C", true, nil, false},
		{"changed", "release", "M", true, []string{"t1"}, false},
		{"null", "release", "M", false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := vector(t, tc.scope)
			if q.Run == nil {
				q.Roster.TaskIDs = tc.tasks
			}
			if tc.sameCommit {
				q.BaseRef = q.HeadCommit
			}
			q.Roster.Files[0].Status = tc.status
			// Hash even invalid scopes so a stale digest cannot cause the refusal.
			q.InputID = ""
			q.InputID = fmt.Sprintf("%x", sha256.Sum256(wire(t, q)))
			if _, err := reviewer.DecodeRequest(wire(t, q)); (err == nil) != tc.accept {
				t.Fatalf("want accepted=%t, got %v", tc.accept, err)
			}
		})
	}
}

func TestRequestScopesAndDigest(t *testing.T) {
	// Independent SHA-256 vectors over compact V1 bytes without input_id.
	for scope, want := range map[string]string{
		"release": "161833e79f5f6d0bc1e315e13e28881706d303c61b6a55a4275d20911ecaf47f",
		"run":     "bc162f946c0e03e19e289e674ccef3a5c727e1e19086a860eb90c0a2c183edd7",
	} {
		t.Run(scope, func(t *testing.T) {
			q := vector(t, scope)
			if got, err := q.Digest(); err != nil || got != want || q.InputID != want {
				t.Fatalf("%s digest=%s want %s (%v)", scope, got, want, err)
			}
			got, err := reviewer.DecodeRequest(wire(t, q))
			if err != nil || got.InputID != want || (got.Run != nil) != (scope == "run") {
				t.Fatalf("decode %s: %v", scope, err)
			}
			q.Guidance += "."
			if _, err := reviewer.DecodeRequest(wire(t, q)); err == nil {
				t.Error("digest mismatch accepted")
			}
		})
	}
}
func TestDigestBindsMaterialInputs(t *testing.T) {
	for name, change := range map[string]func(*reviewer.Request){
		"project":    func(q *reviewer.Request) { q.ProjectID += "2" },
		"run":        func(q *reviewer.Request) { q.Run.RunID += "2" },
		"occurrence": func(q *reviewer.Request) { q.Run.BindingIndex++ },
		"base":       func(q *reviewer.Request) { q.BaseRef = strings.Repeat("1", 40) },
		"head":       func(q *reviewer.Request) { q.HeadCommit = strings.Repeat("2", 40) },
		"root":       func(q *reviewer.Request) { q.Root += "/sub" },
		"roster":     func(q *reviewer.Request) { q.Roster.Files[0].Status = "A" },
		"guidance":   func(q *reviewer.Request) { q.Guidance += " " },
		"focus":      func(q *reviewer.Request) { q.Focus = "security" },
		"provider": func(q *reviewer.Request) {
			q.Reviewer.Provider.Component = "other"
			q.Reviewer.Owner = q.Reviewer.Provider
		},
		"config": func(q *reviewer.Request) { q.Reviewer.ConfigSHA256 = strings.Repeat("1", 64) },
		"policy": func(q *reviewer.Request) { q.PolicySHA256 = strings.Repeat("2", 64) },
	} {
		q := vector(t, "run")
		change(&q)
		if got, err := q.Digest(); err != nil || got == q.InputID {
			t.Errorf("%s: digest %q, error %v", name, got, err)
		}
	}
}

func TestInvalidRequest(t *testing.T) {
	for name, change := range map[string]func(*reviewer.Request){
		"neither":      func(q *reviewer.Request) { q.ReleaseID = "" },
		"both":         func(q *reviewer.Request) { q.Run = vector(t, "run").Run },
		"relative":     func(q *reviewer.Request) { q.Root = "project" },
		"alias":        func(q *reviewer.Request) { q.Roster.Files[0].Path = "a/../b" },
		"status":       func(q *reviewer.Request) { q.Roster.Files[0].Status = "R" },
		"empty":        func(q *reviewer.Request) { q.Roster.Files = nil },
		"duplicate":    func(q *reviewer.Request) { q.Roster.Files = append(q.Roster.Files, q.Roster.Files[0]) },
		"order":        func(q *reviewer.Request) { q.Roster.TaskIDs = []string{"z", "a"} },
		"version":      func(q *reviewer.Request) { q.Version = 2 },
		"width":        func(q *reviewer.Request) { q.HeadCommit = strings.Repeat("a", 64) },
		"commit":       func(q *reviewer.Request) { q.HeadCommit = q.BaseRef },
		"trust":        func(q *reviewer.Request) { q.Reviewer.TrustKind = "cloud" },
		"run-provider": func(q *reviewer.Request) { *q = vector(t, "run"); q.Reviewer.Owner.Component = "other" },
		"run-task":     func(q *reviewer.Request) { *q = vector(t, "run"); q.Run.TaskID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			q := vector(t, "release")
			change(&q)
			if _, err := q.Digest(); err == nil {
				t.Error("digest accepted invalid fields")
			}
			if _, err := reviewer.DecodeRequest(wire(t, q)); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
	raw := string(wire(t, vector(t, "run")))
	for _, field := range []string{`,"bytes":0`, `,"binding_index":0`} {
		for _, replacement := range []string{"", strings.TrimSuffix(field, "0") + "null"} {
			mutated := strings.Replace(raw, field, replacement, 1)
			if mutated == raw {
				t.Fatal("fixture missing " + field)
			}
			if _, err := reviewer.DecodeRequest([]byte(mutated)); err == nil {
				t.Errorf("missing/null %s accepted", field)
			}
		}
	}
}

func approval(q reviewer.Request) reviewer.Response {
	return reviewer.Response{Version: 1, InputID: q.InputID, Disposition: reviewer.Approved, Findings: []reviewer.Finding{}, Summary: "Complete", ReviewerID: "observer", TrustKind: "external", Model: "model-b"}
}
func TestReviewerRoundTrip(t *testing.T) {
	for _, tc := range []struct{ trust, kind, model, disposition string }{
		{"external", "", "model-b", "APPROVED"}, {"external", "", "model-b", "REJECTED"},
		{"deterministic", "", "", "STRUCTURAL_PRECONDITION_PASSED"},
		{"human", "human", "", "APPROVED"}, {"human", "agent", "model-b", "APPROVED"},
	} {
		q := vector(t, "release")
		q.Reviewer.TrustKind, q.Reviewer.Model = tc.trust, tc.model
		q.InputID, _ = q.Digest()
		resp := approval(q)
		resp.TrustKind, resp.ReviewerKind, resp.Model, resp.Disposition = tc.trust, tc.kind, tc.model, tc.disposition
		out := reviewer.DecodeOutcome(q, reviewer.Success, wire(t, resp))
		if out.Verdict == nil || out.Verdict.Disposition != tc.disposition || out.Retryable() {
			t.Errorf("%+v: %+v", tc, out)
		}
	}
}
func TestApprovalPreservesHighFinding(t *testing.T) {
	for _, scope := range []string{"run", "release"} {
		q := vector(t, scope)
		resp := approval(q)
		resp.Findings = []reviewer.Finding{{Severity: "HIGH", File: "a.go", Message: "Bounds"}}
		for _, d := range []string{"APPROVED", "NEEDS_REVISION"} {
			resp.Disposition = d
			out := reviewer.DecodeOutcome(q, reviewer.Success, wire(t, resp))
			if out.Verdict == nil || len(out.Verdict.Findings) != 1 || out.Verdict.Findings[0].Severity != "HIGH" || out.Verdict.Disposition != d {
				t.Errorf("lost verdict or veto: %+v", out)
			}
		}
	}
}
func noVerdict(t *testing.T, q reviewer.Request, completion reviewer.Completion, raw []byte) {
	t.Helper()
	out := reviewer.DecodeOutcome(q, completion, raw)
	if out.Verdict != nil || !out.Retryable() || out.Reason == "" {
		t.Errorf("expected retryable inability, got %+v", out)
	}
}
func TestCompletionFailureDominatesOutput(t *testing.T) {
	q := vector(t, "run")
	resp := approval(q)
	for _, d := range []string{"APPROVED", "REJECTED"} {
		resp.Disposition = d
		for _, failure := range []reviewer.Completion{0, reviewer.Timeout, reviewer.Canceled, reviewer.Crashed, reviewer.StartFailed, reviewer.ExitFailed, reviewer.Truncated, reviewer.ReadFailed} {
			noVerdict(t, q, failure, wire(t, resp))
		}
	}
}
func TestMalformedResponseHasNoVerdict(t *testing.T) {
	q := vector(t, "release")
	raw := string(wire(t, approval(q)))
	for _, bad := range []string{"", "null", "{", raw + "{}", string([]byte{0xff}), strings.Repeat(" ", 1<<20) + raw,
		strings.Repeat("[", 14) + strings.Repeat("]", 14), `{"extra":1,` + raw[1:], `{"version":1,` + raw[1:],
		`{"Version":1,` + raw[1:], strings.Replace(raw, `"model":"model-b"`, `"model":null`, 1)} {
		noVerdict(t, q, reviewer.Success, []byte(bad))
	}
	for _, pair := range [][2]string{
		{"APPROVED", "NO_VERDICT"},
		{"APPROVED", "NEEDS_REVISION"},
		{"APPROVED", "PASS"},
		{"APPROVED", "STRUCTURAL_PRECONDITION_PASSED"},
		{"observer", "other"},
		{"model-b", "other"},
		{"Complete", " "},
		{"external", "human"},
		{q.InputID, vector(t, "run").InputID},
		{`"version":1`, `"version":2`},
		{`"summary"`, `"Summary"`},
		{"[]", "null"},
		{"[]", "[null]"},
		{"[]", `[{"file":"a.go","message":"x","severity":"LOW","line":0}]`},
		{"[]", "1"},
		{"[]", `[{"file":"a.go","file":"b.go"}]`},
		{"[]", `[{"file":"b.go","message":"x","severity":"LOW"}]`},
		{"[]", `[{"file":"a.go","message":"x","severity":"UNKNOWN"}]`},
	} {
		t.Run(pair[0]+pair[1], func(t *testing.T) {
			noVerdict(t, q, reviewer.Success, []byte(strings.Replace(raw, pair[0], pair[1], 1)))
		})
	}
}

func TestHumanResponseRequiresExplicitModel(t *testing.T) {
	q := vector(t, "release")
	q.Reviewer.TrustKind, q.Reviewer.Model = "human", ""
	q.InputID, _ = q.Digest()
	r := approval(q)
	r.TrustKind, r.ReviewerKind, r.Model = "human", "human", ""
	raw := string(wire(t, r))
	for _, replacement := range []string{"", `,"model":null`} {
		noVerdict(t, q, reviewer.Success, []byte(strings.Replace(raw, `,"model":""`, replacement, 1)))
	}
}

func TestExternalReviewerConsumer(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mod := fmt.Sprintf(`module example.org/consumer
go 1.27.0
require (
 wefthq.dev/weft v0.0.0
 wefthq.dev/weft/core v0.0.0
)
replace wefthq.dev/weft => %q
replace wefthq.dev/weft/core => %q
`, root, filepath.Join(root, "core"))
	source := `package consumer
import "wefthq.dev/weft/plugins/weft-local/reviewer"
func Decode(in,out []byte) reviewer.Outcome{
 q,err:=reviewer.DecodeRequest(in)
 if err!=nil{panic(err)}
 return reviewer.DecodeOutcome(q,reviewer.Success,out)
}`
	for name, data := range map[string]string{"go.mod": mod, "consumer.go": source} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "go", "build", "-mod=mod", ".")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOWORK=off", "GOPROXY=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("external consumer: %s (%v)", output, err)
	}
}
