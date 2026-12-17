//go:build darwin || linux

package adhocorch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// The stock workflow uses the baseline engine for all three roles. Keep the
// author's native event stream and read the review pins from the actual prompt.
func installVerdictReviewer(t *testing.T, f aoFixture, correct bool) {
	t.Helper()
	args := f.dispatchArgs()
	index := slices.Index(args, "--executor")
	if index < 0 || index+1 >= len(args) {
		t.Fatal("missing dispatch engine")
	}
	engine := args[index+1]
	script := strings.ReplaceAll(e2eutil.OrchestrationAuthorEngine, "ENGINE", engine)
	const condition = `[ -z "$resume" ] && grep -Fq ".weft/artifacts/problem_analysis.md" "$m.prompt"; then`
	const branch = "if " + condition
	if strings.Count(script, branch) != 1 {
		t.Fatal("missing author branch")
	}
	invalid := `[ "$n" = 2 ]`
	if !correct {
		invalid = "true"
	}
	review := `if grep -q 'Independently review the exact stored design' "$m.prompt"; then
  [ "$n" -le 3 ] || exit 1
  sess="review-$i"
  input=$(sed -n '/Stored artifact review input/,$p' "$m.prompt" | head -n 2 | tail -n 1)
  pin() { printf '%s' "$input" | sed -n "s/.*\"$1\": *\"\([^\"]*\)\".*/\1/p"; }
  verdict=APPROVED
  findings='[]'
  if ` + invalid + `; then
    verdict=NEEDS_REVISION
    findings='[{"message":"one","severity":"LOW"},{"message":"two","severity":"INFO"},{"message":"three","severity":"major"}]'
  fi
  printf '{"version":1,"stored_ref":"%s","revision":"%s","structural_review_id":"%s","verdict":"%s","findings":%s}\n' \
    "$(pin stored_ref)" "$(pin revision)" "$(pin receipt)" "$verdict" "$findings" > .weft/artifacts/design-verdict.json
elif ` + condition
	script = strings.Replace(script, branch, review, 1)
	executortest.WriteFakeEngine(t, filepath.Join(f.bin, engine), executortest.WithReadinessArgv(script, "login", "status"))
}

func TestArtifactReviewInvalidSeverityRewritesOnceThenEscalates(t *testing.T) {
	aoAttribute(t, aoResolveBinary(t))
	for _, outcome := range []string{"completed", "escalated"} {
		t.Run(outcome, func(t *testing.T) {
			f := newAOFixture(t, aoOptions{stock: true, processName: aoStockProcess})
			correct := outcome == "completed"
			installVerdictReviewer(t, f, correct)
			f.run(t, "tasks", "update", "--task-id", f.task, "--status", "needs_design")
			// Allow a minute each for author, both reviews, implementation and settlement.
			result := f.exec(t, 5*time.Minute, f.root, f.dispatchArgs()...)
			aoAssertTerminal(t, result, outcome)
			w := f.witnesses(t)
			state := f.runState(t, aoTerminal(t, result.out).get("run"))
			v := state.Visits
			want := 3
			if correct {
				want++
			}
			if len(w) != want || len(v) != want || v[0].Stage != "needs_design" || v[1].Stage != "design_ready" || v[2].Stage != "design_ready" {
				t.Fatalf("expected exactly two reviewer visits: %v, launches=%d", v, len(w))
			}
			if v[1].ActorRef == v[2].ActorRef || v[1].ActorRef == state.AuthorRef || v[2].ActorRef == state.AuthorRef || w[1].Session == w[2].Session || w[2].resumed() {
				t.Fatal("reviewer identity or session reused")
			}
			_, tail, ok := strings.Cut(w[2].Prompt, "BEGIN REVIEW DATA")
			data, _, end := strings.Cut(tail, "END REVIEW DATA")
			if !ok || !end || !strings.Contains(data, "finding 2 has invalid severity") || !strings.Contains(data, "major") || strings.Contains(w[2].Prompt, "Revise the design to satisfy") {
				t.Fatalf("missing or misdirected rewrite feedback: %s", data)
			}
			assertVerdictReceipts(t, f, state.RunID, data, correct)
			if correct {
				if v[3].Stage != "implement_design" || w[3].argValue("resume", 1) != w[0].Session || aoAttestation(t, f)["reviewer_id"] != v[2].ActorRef || aoResultLine(t, result.out).get("head") == "" {
					t.Fatal("corrected approval did not resume the author and deliver a result")
				}
				return
			}
			if f.taskStatus(t) != "escalated" || f.object(t, "designs", "get_by_task", "--task-id", f.task)["attestation"] != nil {
				t.Fatal("invalid verdict advanced the task")
			}
			if _, err := os.Stat(w[2].Cwd); err != nil {
				t.Fatal(err)
			}
			db, ok := aoOpenDB(t, f.db)
			if !ok {
				t.Fatal("missing task store")
			}
			defer func() { _ = db.Close() }()
			var raw []byte
			var count int
			var event executor.EscalationEvent
			if err := db.QueryRowContext(t.Context(), "SELECT count(*), min(event_json) FROM pending_escalations WHERE task_id=?", f.task).Scan(&count, &raw); err != nil || count != 1 || json.Unmarshal(raw, &event) != nil || event.Reason != "ARTIFACT_VERDICT_REWRITE_EXHAUSTED" || event.RevisionCount != 1 {
				t.Fatalf("expected one rewrite escalation: %v count=%d event=%s", err, count, raw)
			}
		})
	}
}

func assertVerdictReceipts(t *testing.T, f aoFixture, run, feedback string, correct bool) {
	t.Helper()
	db, ok := aoOpenDB(t, f.daemonDB)
	if !ok {
		t.Fatal("missing journal")
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), `SELECT r.request,r.outcome FROM adhoc_operations o JOIN adhoc_issued_references r ON r.operation_id=o.operation_id WHERE o.run_id=? AND o.kind='artifact' AND o.state='confirmed'`, run)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	pins := map[uint64]string{}
	operations := map[string]bool{}
	for rows.Next() {
		var req, ack []byte
		if err := rows.Scan(&req, &ack); err != nil {
			t.Fatal(err)
		}
		var p daemonproto.AdhocEffectParams
		var receipt daemonproto.AdhocEffectReceipt
		if json.Unmarshal(req, &p) != nil || json.Unmarshal(ack, &receipt) != nil {
			t.Fatal("invalid journal entry")
		}
		cmd, err := daemonproto.DecodeTaskAdhocCommand(p.Operation.Command)
		if err != nil || cmd.Artifact == nil {
			t.Fatalf("invalid intent: %v", err)
		}
		r := cmd.Artifact
		if r.Phase != "publish" || r.Binding.Stage != "design_ready" {
			continue
		}
		pins[r.Binding.Visit] = executor.ArtifactDigest(r.Inputs)
		if len(r.Inputs) != 1 || r.OperationKey == "" || operations[r.OperationKey] || r.OperationKey != p.Operation.OperationID {
			t.Fatal("unbound verdict")
		}
		operations[r.OperationKey] = true
		if correct && r.Binding.Visit == 3 {
			if receipt.Artifact == nil || receipt.Artifact.Review != "approved" {
				t.Fatal("missing approval receipt")
			}
		} else if receipt.Phase != "refused" || receipt.Artifact != nil || receipt.ArtifactReason != "ARTIFACT_VERDICT_INVALID" || !strings.Contains(receipt.Refusal, "finding 2 has invalid severity") || !strings.Contains(feedback, receipt.Refusal) {
			t.Fatalf("wrong refusal: %+v", receipt)
		}
	}
	if err := rows.Err(); err != nil || len(operations) != 2 || len(pins) != 2 || pins[2] == "" || pins[2] != pins[3] {
		t.Fatalf("review pins changed: %v %v", pins, err)
	}
}
