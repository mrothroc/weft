//go:build darwin || linux

package adhocorch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/shlex"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func noDefaults(t *testing.T) aoFixture {
	t.Helper()
	f := newAOFixture(t, aoOptions{stock: true, daemon: func(aoFixture) string {
		return strings.NewReplacer("    model: ao-design-model\n", "", "    model: ao-review-model\n", "").Replace(aoDaemonYAML)
	}})
	// Recovery selects the original authority journal and rejects explicit DB routing.
	f.env = e2eutil.WithoutEnv(f.env, "WEFT_DB")
	// Even a regression selecting the first inventory member must stay offline.
	for _, name := range []string{"claude", "opencode"} {
		executortest.WriteFakeEngine(t, filepath.Join(f.bin, name), "#!/bin/sh\nexit 1\n")
	}
	return f
}

func assertNoDispatch(t *testing.T, f aoFixture) {
	t.Helper()
	if f.taskStatus(t) != "todo" || len(f.witnesses(t)) != 0 {
		t.Fatal("refusal changed the task or ran an engine")
	}
	if db, ok := aoOpenDB(t, f.daemonDB); ok {
		var tables int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_admissions'").Scan(&tables); err != nil {
			t.Fatal(err)
		}
		if tables > 0 {
			var count int
			if err := db.QueryRow("SELECT count(*) FROM dispatch_admissions").Scan(&count); err != nil || count != 0 {
				t.Fatalf("admissions=%d err=%v", count, err)
			}
		}
	}
}

func TestAdhocStoredTaskReportsAllMissingInputs(t *testing.T) {
	f := noDefaults(t)
	for _, format := range []string{"text", "json"} {
		r := f.exec(t, time.Minute, f.root, "tasks", "dispatch", f.task, "--placement", "adhoc", "--output-format", format)
		if r.code != 2 {
			t.Fatal(r)
		}
		assertNoDispatch(t, f)
		next := r.out
		if format == "json" {
			var d struct {
				Outcome  string
				Exit     int    `json:"exit_code"`
				Kind     string `json:"error_kind"`
				Next     string `json:"next_step"`
				Run      string `json:"run_id"`
				Terminal string `json:"provider_terminal"`
			}
			if json.Unmarshal([]byte(r.out), &d) != nil || d.Outcome != "refused" || d.Exit != 2 || d.Kind != "EXECUTOR_REQUIRED" || d.Run != "" || d.Terminal != "none" {
				t.Fatal(r)
			}
			next = d.Next
		} else if strings.Count(next, "outcome=") != 1 || !strings.Contains(next, `outcome=refused exit_code=2 run="" placement=adhoc provider_terminal=none`) || !strings.Contains(next, "EXECUTOR_REQUIRED") {
			t.Fatal(r)
		}
		for _, want := range []string{"--executor", "--model", "--workflow", "claude, codex, opencode, pi"} {
			if !strings.Contains(next, want) {
				t.Fatalf("missing %s: %s", want, r)
			}
		}
	}
}

func TestAdhocMultipleExecutorsRequireSelection(t *testing.T) {
	f := noDefaults(t)
	r := f.exec(t, time.Minute, f.root, "tasks", "dispatch", f.task, "--placement", "adhoc", "--model", "ao-design-model", "--workflow", aoStockProcess)
	if r.code != 2 || !strings.Contains(r.out, "EXECUTOR_REQUIRED") || !strings.Contains(r.out, "codex") || !strings.Contains(r.out, "pi") || !strings.Contains(r.out, `run=""`) {
		t.Fatal(r)
	}
	assertNoDispatch(t, f)
}

func printedCommand(t *testing.T, msg, prefix string) []string {
	t.Helper()
	for i, part := range strings.Split(msg, "`") {
		if i%2 == 1 && strings.HasPrefix(part, prefix) {
			args, err := shlex.Split(part)
			if err != nil {
				t.Fatal(err)
			}
			return args[1:]
		}
	}
	t.Fatalf("no %s in %s", prefix, msg)
	return nil
}

func TestAdhocRecoveryDesignReadyPrintedRerun(t *testing.T) {
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		t.Skip("dispatcher identity recovery requires a privileged Linux process view")
	}
	f := noDefaults(t)
	f.run(t, "tasks", "update", "--task-id", f.task, "--status", "needs_design")
	script := strings.ReplaceAll(e2eutil.OrchestrationAuthorEngine, "ENGINE", "codex")
	script = strings.Replace(script, `resume=""`, `if grep -q 'Independently review the exact stored design' "$m.prompt"; then
 [ ! -e "$d/review" ] || exit 1
 touch "$d/review"
 exec sleep 60
fi
resume=""`, 1)
	executortest.WriteFakeEngine(t, filepath.Join(f.bin, "codex"), executortest.WithReadinessArgv(script, "login", "status"))
	p := f.start(t, time.Minute, f.dispatchArgs("--model", "ao-design-model", "--workflow", aoStockProcess)...)
	defer func() {
		select {
		case <-p.done:
		default:
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	}()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-p.done:
			t.Fatal(p.result(t))
		case <-tick.C:
		}
		if _, err := os.Stat(filepath.Join(f.witness, "review")); err == nil {
			break
		}
	}
	if f.taskStatus(t) != "design_ready" {
		t.Fatal("review without design_ready")
	}
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if r := p.result(t); r.code != 130 {
		t.Fatal(r)
	}
	var list struct {
		Bindings []adhoclease.BindingRecoveryEntry `json:"retained_bindings"`
	}
	raw := f.run(t, "workspace", "recovery-list", "--root", f.root, "--json")
	if json.Unmarshal([]byte(raw), &list) != nil || len(list.Bindings) != 1 {
		t.Fatal(raw)
	}
	b := list.Bindings[0]
	args := b.Command
	if b.Task != f.task || len(args) < 3 || args[0] != "weft" || args[len(args)-1] != "<reason>" {
		t.Fatal(b)
	}
	args[len(args)-1] = "settle interrupted review"
	policy := f.run(t, args[1:]...)
	release := printedCommand(t, policy, "weft tasks release ")
	id := slices.Index(release, "YOUR_ID")
	if id < 0 {
		t.Fatal(policy)
	}
	release[id] = "planner"
	refused := f.exec(t, time.Minute, f.root, release...)
	var failure struct{ Message string }
	if refused.code == 0 || json.NewDecoder(strings.NewReader(refused.out+refused.stderr)).Decode(&failure) != nil {
		t.Fatal(refused)
	}
	f.run(t, printedCommand(t, failure.Message, "weft tasks update ")...)
	if f.taskStatus(t) != "needs_design" {
		t.Fatal("repair did not restore design entry")
	}
	rerun := printedCommand(t, policy, "weft tasks dispatch ")
	if !slices.Equal(rerun, []string{"tasks", "dispatch", "--task-id", f.task, "--placement", "adhoc", "--executor", "codex", "--workflow", aoStockProcess, "--model", "ao-design-model"}) {
		t.Fatal(rerun)
	}
	r := f.exec(t, time.Minute, f.root, rerun...)
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.db)
	var actor, run string
	err := db.QueryRow(`SELECT json_extract(CAST(receipt AS TEXT),'$.actor_id'), json_extract(CAST(receipt AS TEXT),'$.run.run_id')
 FROM adhoc_effect_consumptions WHERE effect_kind='reserve' AND outcome='receipt' AND effect_phase='reserved' AND binding_id<>?`, b.ID).Scan(&actor, &run)
	if err != nil || actor == "" || run == "" || run == b.Run || !strings.Contains(r.out, `state="needs_design"`) || strings.Contains(r.out, "EXECUTOR_REQUIRED") || strings.Contains(r.out, "STAGE_MODEL_REQUIRED") {
		t.Fatalf("fresh reservation: %v %s", err, r)
	}
}
