//go:build darwin || linux

package adhocorch

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func freshFixture(t *testing.T, scenario string) aoFixture {
	t.Helper()
	reviewer := "reviewer"
	if scenario == "unknown" {
		reviewer = "missing"
	}
	workflow := strings.NewReplacer("engine: codex", "engine: pig", ", options: {effort: high}", "", ", options: {effort: medium}", "", "engine: pi", "engine: "+reviewer).Replace(aoProcessYAML)
	f := newAOFixture(t, aoOptions{process: workflow, daemon: func(f aoFixture) string {
		installFreshReviewer(t, f, scenario)
		bin := f.bin
		return fmt.Sprintf(`executors:
  - name: pig
    adapter: pi
    binary_path: %q
    model: ao-design-model
    max_concurrent: 1
    env_allowlist: [PATH, TMPDIR, AO_WITNESS]
  - name: reviewer
    adapter: %s
    binary_path: %q
    max_concurrent: 1
    env_allowlist: [PATH, TMPDIR, AO_WITNESS]
`, filepath.Join(bin, "pi"), builtins.DefaultRequiredExecutorConfigs()[0].Adapter, filepath.Join(bin, "reviewer"))
	}})
	author, _, ok := strings.Cut(e2eutil.OrchestrationAuthorEngine, `thread="$sess"`)
	if !ok {
		t.Fatal("missing author stream")
	}
	author += strings.Replace(e2eutil.PiNativeSession("sess"), `if [ -n "$native_session_path" ];`, `if [ -n "$native_session_path" ] && [ ! -s "$native_session_path" ];`, 1) + "\n" + executortest.PiStreamScript(executortest.PiSuccess("author complete"))
	author = strings.ReplaceAll(author, "ENGINE", "pi")
	author = strings.Replace(author, `[ -z "$resume" ] && grep`, `[ "$n" = 1 ] && grep`, 1)
	author = strings.Replace(author, `sess="ao-design-session-$i"`, `sess="author-session"`, 1)
	if scenario == "absent" {
		// Configuration has admitted both executables by the time the author runs.
		author += `
mv "$(dirname "$0")/reviewer" "$d/removed"
`
	}
	executortest.WriteFakeEngine(t, filepath.Join(f.bin, "pi"), author)
	return f
}

func installFreshReviewer(t *testing.T, f aoFixture, scenario string) {
	t.Helper()
	script, _, found := strings.Cut(e2eutil.OrchestrationReviewerEngine, executortest.PiStreamScript(executortest.PiSuccess("ao review complete")))
	if !found {
		t.Fatal("missing reviewer stream")
	}
	script = strings.Replace(script, `flat=$(tr -d '\n' < "$m.prompt")`, `flat=$(sed -n '/Stored artifact review input/,$p' "$m.prompt" | head -n 2 | tail -n 1)`, 1)
	script = strings.ReplaceAll(script, "ENGINE", "reviewer") + `
echo "$$" > "$m.pid"
# A dispatch-time readiness probe (auth status) carries no prompt. Count only
# review executions so the probe cannot consume the first review's rewrite
# trigger; the ordinal $n would otherwise count the probe as review one.
reviews=0
for f in "$d"/reviewer-*.prompt; do
  if [ -s "$f" ]; then reviews=$((reviews + 1)); fi
done
if [ -f "$d/rewrite" ] && [ "$reviews" = 1 ]; then
  printf '{"version":1,"stored_ref":"%s","revision":"%s","structural_review_id":"%s","verdict":"NEEDS_REVISION","findings":[{"message":"one","severity":"LOW"},{"message":"two","severity":"INFO"},{"message":"three","severity":"major"}]}\n' "$stored" "$revision" "$receipt" > .weft/artifacts/design-verdict.json
fi
echo '{"type":"result","subtype":"success","result":"review finished"}'
`
	if scenario == "rewrite" {
		aoWrite(t, filepath.Join(f.witness, "rewrite"), "", 0600)
	}
	if scenario == "exit" {
		script += "exit 1\n"
	}
	binary := filepath.Join(f.bin, "reviewer")
	executortest.WriteFakeEngine(t, binary, script)
	if scenario == "fresh" {
		control := aoFixture{witness: t.TempDir()}
		cmd := exec.CommandContext(t.Context(), binary, "--print")
		cmd.Dir = t.TempDir()
		cmd.Env = append(cmd.Environ(), "AO_WITNESS="+control.witness)
		cmd.Stdin = strings.NewReader("Stored artifact review input\n{}\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("capture control: %v %s", err, out)
		}
		if got := control.witnesses(t); len(got) != 1 || !slices.Equal(got[0].Argv, []string{"--print"}) {
			t.Fatal("capture control failed")
		}
	}
}

func TestIndependentReviewerOnDifferentEngineStartsFreshSession(t *testing.T) {
	aoAttribute(t, aoResolveBinary(t))
	for _, scenario := range []string{"fresh", "absent", "unknown", "rewrite", "exit"} {
		t.Run(scenario, func(t *testing.T) {
			f := freshFixture(t, scenario)
			args := f.dispatchArgs()
			args[slices.Index(args, "--executor")+1] = "pig"
			result := f.exec(t, 5*time.Minute, f.root, args...)
			if scenario == "absent" {
				// Readback commands load the project configuration again.
				if err := os.Rename(filepath.Join(f.witness, "removed"), filepath.Join(f.bin, "reviewer")); err != nil {
					t.Fatalf("author failed to remove reviewer: %v\n%s", err, result)
				}
			}
			state := f.runState(t, aoTerminal(t, result.out).get("run"))
			all := f.witnesses(t)
			w := aoExecutions(all)
			for _, a := range all {
				t.Logf("engine=%s argv=%q", a.Engine, a.Argv)
			}
			v := state.Visits
			for _, visit := range v {
				t.Logf("visit=%d stage=%s mode=%s status=%s", visit.Number, visit.Stage, visit.Mode, visit.Status)
			}
			if aoStateIndex(t, result.out, "design_ready") < 0 || len(v) == 0 || v[0].Stage != "needs_design" || v[0].Status != "complete" || len(w) == 0 || w[0].Engine != "pi" || v[0].SelectedEngine != "pig" {
				t.Fatalf("author did not reach review: %s", result)
			}
			// Dispatch probes each effective stage engine once before admission.
			// The registered review engine must be probed exactly once, before its
			// first execution; an unregistered engine is not probed at all.
			probes := aoReadinessProbes(all)
			if scenario == "unknown" {
				if len(probes) != 0 {
					t.Fatalf("unregistered review engine was probed: %v", probes)
				}
			} else if len(probes) != 1 || probes[0].Engine != "reviewer" || probes[0].Index != "001" {
				t.Fatalf("want exactly one dispatch-time reviewer probe, got %v", probes)
			}
			grants := f.grants(t)
			if len(grants) != 1 || !grants[0].TerminalOperationID.Valid {
				t.Fatal("missing terminal operation")
			}
			terminal := f.operation(t, grants[0].TerminalOperationID.String)
			if terminal.State != "confirmed" {
				t.Fatal("unconfirmed terminal operation")
			}
			if scenario == "exit" {
				aoAssertTerminal(t, result, "failed")
				if terminal.Kind != "fail" || len(w) != 2 || len(v) != 2 || v[1].LaunchNonce != "" {
					t.Fatal("failed process authorized review")
				}
				return
			}
			if result.code == 3 {
				db, ok := aoOpenDB(t, f.db)
				if !ok {
					t.Fatal("no task store")
				}
				defer func() { _ = db.Close() }()
				var raw []byte
				var count int
				var event executor.EscalationEvent
				err := db.QueryRowContext(t.Context(), "SELECT count(*), min(event_json) FROM pending_escalations WHERE task_id=?", f.task).Scan(&count, &raw)
				if err != nil || count != 1 || json.Unmarshal(raw, &event) != nil {
					t.Fatalf("missing escalation: %v", err)
				}
				t.Logf("escalation=%s", event.Reason)
				if event.Reason != "STAGE_ENGINE_UNAVAILABLE" {
					t.Errorf("wrong reviewer failure: %s", event.Reason)
				}
			}
			if scenario == "absent" || scenario == "unknown" {
				aoAssertTerminal(t, result, "escalated")
				if terminal.Kind != "escalate" || f.taskStatus(t) != "escalated" || f.object(t, "designs", "get_by_task", "--task-id", f.task)["attestation"] != nil {
					t.Fatal("expected one escalation without approval")
				}
				if scenario == "absent" {
					db, ok := aoOpenDB(t, f.daemonDB)
					if !ok {
						t.Fatal("missing launch journal")
					}
					defer func() { _ = db.Close() }()
					var count int
					err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM adhoc_execution_drains WHERE lease_token=? AND phase='drained' AND json_extract(drain_receipt,'$.not_started') AND json_extract(drain_receipt,'$.drain_known')`, grants[0].LeaseToken).Scan(&count)
					if err != nil || count != 1 {
						t.Fatalf("expected one acknowledged start failure, got %d: %v", count, err)
					}
				}
				if len(w) != 1 || (scenario == "unknown" && len(v) != 1) || (scenario == "absent" && (len(v) != 2 || v[1].Status != "aborted" || v[1].LaunchNonce != "")) {
					t.Fatal("unexpected execution on refusal")
				}
				return
			}
			aoAssertTerminal(t, result, "completed")
			if terminal.Kind != "complete" {
				t.Fatal("expected confirmed completion")
			}
			line := aoResultLine(t, result.out)
			if line.get("result") != "validated" || line.get("head") == line.get("base") || aoGitOK(t, f.root, "rev-parse", line.get("ref")) != line.get("head") {
				t.Fatal("missing retained result")
			}
			want := 3
			if scenario == "rewrite" {
				want++
			}
			if len(w) != want || len(v) != want {
				t.Fatalf("want %d visits and launches", want)
			}
			if scenario == "rewrite" {
				if v[1].ActorRef == v[2].ActorRef || v[1].LaunchNonce == v[2].LaunchNonce {
					t.Fatal("reused review proof")
				}
				assertVerdictReceipts(t, f, state.RunID, w[3].Prompt, true)
			} else {
				stored := f.object(t, "designs", "get_by_task", "--task-id", f.task)
				aoCheckPublication(t, state, e2eutil.StringField(t, stored, "id"), e2eutil.StringField(t, stored, "content"))
			}
			for i, a := range w[2:] {
				checkFreshReceipt(t, f, grants[0], v[i+1], a, state.AuthorRef)
			}
			att := aoAttestation(t, f)
			if id := att["reviewer_id"]; id != v[want-2].ActorRef || att["design_author"] != state.AuthorRef || id == att["design_author"] || id == att["task_claimant"] || att["verdict"] != "APPROVED" {
				t.Fatal("wrong attestation")
			}
			anchor := state.Sessions["needs_design"]
			if anchor.SessionID == "" || v[0].Session.SessionID != anchor.SessionID || v[want-1].Session.SessionID != anchor.SessionID || w[0].argValue("--session", 1) == "" || w[0].argValue("--session", 1) != w[1].argValue("--session", 1) {
				t.Fatal("lost author session")
			}
			if at := aoStateIndex(t, result.out, "design_resume"); at < 0 || at >= aoStateIndex(t, result.out, "implement_design") || f.taskStatus(t) != "verified" {
				t.Fatal("missing approved implementation result")
			}
		})
	}
}

func checkFreshReceipt(t *testing.T, f aoFixture, grant aoGrant, v aoVisit, w aoWitness, author string) {
	t.Helper()
	if w.Engine != "reviewer" || w.Session != "" || !slices.Equal(w.Argv, strings.Fields("--print --verbose --output-format stream-json --include-partial-messages --model ao-review-model")) {
		t.Fatalf("unexpected review argv %q", w.Argv)
	}
	if v.Adapter != builtins.DefaultRequiredExecutorConfigs()[0].Adapter || v.Stage != "design_ready" || v.SelectedEngine != "reviewer" || v.Mode != "fresh_process" || v.IndependentOf != "needs_design" || v.Status != "complete" || v.Session != (aoSession{}) || v.LaunchNonce == "" || v.ActorRef == "" || v.ActorRef == author {
		t.Fatal("invalid independent visit")
	}
	db, ok := aoOpenDB(t, f.daemonDB)
	if !ok {
		t.Fatal("no process store")
	}
	defer func() { _ = db.Close() }()
	var pid string
	err := db.QueryRowContext(t.Context(), `SELECT json_extract(drain_receipt,'$.leader.pid') FROM adhoc_execution_drains WHERE lease_token=? AND execution_id=? AND phase='drained' AND json_extract(drain_receipt,'$.joined') AND json_extract(drain_receipt,'$.drain_known')`, grant.LeaseToken, v.LaunchNonce).Scan(&pid)
	if err != nil || pid != strings.TrimSpace(aoReadFile(t, filepath.Join(f.witness, "reviewer-"+w.Index+".pid"))) {
		t.Fatalf("wrong reviewer process: %v", err)
	}
}
