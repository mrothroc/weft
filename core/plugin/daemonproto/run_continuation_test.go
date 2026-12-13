package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func continuationFixture(t *testing.T) (ContinuationPlan, ContinuationBinding) {
	t.Helper()
	digest := strings.Repeat("a", 64)
	evidence := executor.ParkEvidence{Version: 1, RunID: "prior", Placement: "adhoc", Attempt: 1, Generation: "grant", ExecutionID: "exec", Mode: executor.ExecutionStaged, BaseCommit: strings.Repeat("b", 40), CommonSHA256: digest, DefinitionSHA256: digest}
	source := ContinuationSource{Owner: "provider", Store: "store", TaskID: "task", Fingerprint: digest, Evidence: evidence, Branch: "refs/heads/weft/lease/" + strings.Repeat("a", 32), Head: strings.Repeat("c", 40), Origin: "work", Cursor: "work"}
	plan := ContinuationPlan{Source: source, Placement: "pool", Transfer: executor.ParkContext, SourceRevision: 9, Visit: 3, SourceDigest: digest, SettingsDigest: digest}
	sum, err := ContinuationPlanDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	auth := ContinuationAuthorization{Reference: "reference", Revision: 1, Predecessor: "prior", PlanDigest: sum}
	return plan, ContinuationBinding{Authorization: auth, RunID: "next", ProviderKey: "key", Placement: "pool", AdmissionDigest: digest}
}

func TestRunContinuation(t *testing.T) {
	plan, b := continuationFixture(t)
	args := json.RawMessage(`{"text":"unicode Ω\n","n":9007199254740993}`)
	for _, op := range []string{"inspect", "commit", "bind", "inspect_bound"} {
		t.Run(op, func(t *testing.T) {
			id := ContinuationIdentity{Version: 1, Operation: op, RequestID: "request", Actor: "actor", Scope: "scope"}
			p := RunContinuationParams{ContinuationIdentity: id}
			r := RunContinuationResult{ContinuationIdentity: id}
			switch op {
			case "inspect":
				p.Arguments = args
				r.Source = &plan.Source
				r.Placements = []string{"adhoc", "pool"}
				terminal, _ := json.Marshal(RunContinuationResult{ContinuationIdentity: id, Terminal: "answered"})
				if _, err := DecodeRunContinuationResult(terminal, p); err != nil {
					t.Fatal(err)
				}
			case "commit":
				p.Plan = &plan
				p.PlanDigest = b.Authorization.PlanDigest
				p.Arguments = args
				r.Authorization = &b.Authorization
				r.Receipt = args
			case "bind", "inspect_bound":
				p.Binding = &b
				r.Binding = &b
				if op == "inspect_bound" {
					r.Decision = &executor.ResumeDecision{ID: "decision", Question: "?", Answer: "yes", DecisionType: "answer"}
				}
			}
			input, _ := json.Marshal(p)
			output, _ := json.Marshal(r)
			if p.Arguments != nil {
				null := strings.Replace(string(input), "9007199254740993", "null", 1)
				if _, err := DecodeRunContinuationParams([]byte(null)); err == nil {
					t.Fatal("nested null accepted")
				}
			}
			got, err := DecodeRunContinuationParams(input)
			if err != nil {
				t.Fatal(err)
			}
			if string(got.Arguments) != string(p.Arguments) {
				t.Fatal("opaque input changed")
			}
			if _, err := DecodeRunContinuationResult(output, got); err != nil {
				t.Fatal(err)
			}
			for _, prefix := range []string{`{"unknown":null,`, `{"version":1,`, `{"binding":null,`, `{"plan_digest":null,`} {
				if _, err := DecodeRunContinuationParams([]byte(prefix + string(input[1:]))); err == nil {
					t.Fatal("invalid request accepted", prefix)
				}
				if _, err := DecodeRunContinuationResult([]byte(prefix+string(output[1:])), p); err == nil {
					t.Fatal("invalid response accepted", prefix)
				}
			}
			reject := func(from, to string) {
				t.Helper()
				bad := strings.Replace(string(output), from, to, 1)
				if bad == string(output) {
					t.Fatal("invalid test case", from)
				}
				if _, err := DecodeRunContinuationResult([]byte(bad), p); err == nil {
					t.Fatal("accepted mismatched response", from)
				}
			}
			reject(`"actor":"actor"`, `"actor":"other"`)
			reject(`"version":1`, `"version":2`)
			switch op {
			case "inspect":
				reject("refs/heads/weft/lease/", "../")
				reject(`"pool"`, `"adhoc"`)
			case "commit":
				reject(b.Authorization.PlanDigest, plan.SettingsDigest)
				for _, bad := range []string{
					strings.Replace(string(input), `"visit":3`, `"visit":4`, 1),
					strings.Replace(string(input), `"visit":3`, `"visit":3,"visit":3`, 1),
					strings.Replace(string(input), `"source_digest"`, `"other"`, 1),
				} {
					if _, err := DecodeRunContinuationParams([]byte(bad)); err == nil {
						t.Fatal("accepted altered plan")
					}
				}
			case "bind", "inspect_bound":
				reject(`"next"`, `"foreign"`)
			}
		})
	}
}

func TestRunContinuationWireKeys(t *testing.T) {
	plan, b := continuationFixture(t)
	assertKeys(t, WorkerParkedStart{Start: &executor.ParkedStart{}}, []string{"version", "kind", "start"})
	assertKeys(t, executor.ParkedStart{SourceRevision: 1, SourceAuthor: "a"}, strings.Fields("source_run_id target_run_id task_id decision_id decision_type cursor origin definition_sha256 authorization_digest result transfer source_revision source_author"))
	assertKeys(t, plan.Source.Evidence, strings.Fields("version run_id placement attempt generation execution_id definition_sha256 mode base_commit common_sha256"))
	assertKeys(t, plan.Source, strings.Fields("owner store task_id fingerprint evidence branch head origin cursor"))
	assertKeys(t, plan, strings.Fields("source placement transfer source_revision visit source_digest settings_digest"))
	assertKeys(t, b.Authorization, strings.Fields("reference revision predecessor plan_digest"))
	assertKeys(t, b, strings.Fields("authorization run_id placement provider_key admission_digest"))
	assertKeys(t, RunContinuationParams{Plan: &plan, PlanDigest: "digest", Arguments: json.RawMessage("{}"), Binding: &b}, strings.Fields("version operation request_id scope actor plan plan_digest arguments binding"))
	assertKeys(t, RunContinuationResult{Source: &plan.Source, Placements: []string{"pool"}, Terminal: "answered", Authorization: &b.Authorization, Receipt: json.RawMessage("{}"), Binding: &b, Decision: &executor.ResumeDecision{}}, strings.Fields("version operation request_id scope actor source placements terminal authorization receipt binding decision"))
}
