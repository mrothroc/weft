package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMatrixRequiresEvidence(t *testing.T) {
	path, version, model, timeout := "/bin/fixture", "1.2.3", "model", "3m0s"
	passed, failed := 0, 5
	yes := check{ready, "fixture"}
	fixture := func(name string) enginePreflight {
		return enginePreflight{
			Engine: name, Binary: binaryCheck{yes, &path}, Version: versionCheck{yes, &version},
			Minimum: minimumCheck{check: yes}, Process: processCheck{check: yes},
			Configuration: configurationCheck{check: yes, Model: &model, ModelSource: "flag", Timeout: &timeout},
			Credentials:   credentialCheck{check: yes},
		}
	}
	claude, codex := fixture("claude"), fixture("codex")
	missingPi := enginePreflight{Engine: "pi", Binary: binaryCheck{check: check{absent, "cli_absent"}}}
	report := preflightReport{Engines: []enginePreflight{claude, codex, missingPi, fixture("opencode")}}
	record := foregroundRecord{
		Engine: "claude", WeftVersion: "weft version v0.8.0-test", EnginePath: &path, EngineVersion: &version,
		Model: &model, ModelSource: "flag", Timeout: &timeout, ExitStatus: &passed,
		Argv:    append([]string{"/bin/weft"}, liveArgs("claude", model, "/repo")...),
		Outcome: "completed", RunID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		Result:      &resultRef{"/repo/.git", "refs/heads/result", strings.Repeat("a", 40), strings.Repeat("b", 40)},
		Patch:       "result.patch",
		GitVerified: true, NoPoolObserved: true, RuntimeStateWitness: true,
	}
	for _, tc := range []struct {
		name   string
		change func(*foregroundRecord)
		want   string
	}{
		{"complete", func(*foregroundRecord) {}, "PASS"},
		{"missing_exit", func(r *foregroundRecord) { r.ExitStatus = nil }, "NOT VERIFIED"},
		{"missing_model", func(r *foregroundRecord) { r.Model = nil }, "NOT VERIFIED"},
		{"missing_host_version", func(r *foregroundRecord) { r.WeftVersion = "" }, "NOT VERIFIED"},
		{"missing_result", func(r *foregroundRecord) { r.Result = nil }, "NOT VERIFIED"},
		{"missing_git_proof", func(r *foregroundRecord) { r.GitVerified = false }, "NOT VERIFIED"},
		{"missing_patch", func(r *foregroundRecord) { r.Patch = "" }, "NOT VERIFIED"},
		{"incomplete_argv", func(r *foregroundRecord) { r.Argv = []string{"/bin/weft"} }, "NOT VERIFIED"},
		{"missing_run_id", func(r *foregroundRecord) { r.RunID = "" }, "NOT VERIFIED"},
		{"missing_pool_check", func(r *foregroundRecord) { r.NoPoolObserved = false }, "NOT VERIFIED"},
		{"missing_state_witness", func(r *foregroundRecord) { r.RuntimeStateWitness = false }, "NOT VERIFIED"},
		{"execution_failed", func(r *foregroundRecord) { r.ExitStatus = &failed }, "FAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed, codexRecord := record, record
			tc.change(&changed)
			codexRecord.Engine = "codex"
			codexRecord.Argv = append([]string{"/bin/weft"}, liveArgs("codex", model, "/repo")...)
			m := buildMatrix(report, map[string]foregroundRecord{"claude": changed, "codex": codexRecord}, compareHome(nil, nil))
			if m.Complete != (tc.want == "PASS") || m.Rows[0].Foreground != tc.want || m.Rows[1].Foreground != "PASS" ||
				m.Rows[2].Foreground != "NOT VERIFIED" || m.Rows[2].Reason != "cli_absent" ||
				m.Rows[3].Foreground != "NOT VERIFIED" || !strings.Contains(m.markdown(), "| pi | NOT VERIFIED |") {
				t.Fatalf("unexpected matrix: %+v", m)
			}
		})
	}
	t.Run("rerender_old_observation", func(t *testing.T) {
		dir := t.TempDir()
		if err := writeJSON(filepath.Join(dir, "preflight.json"), report); err != nil {
			t.Fatal(err)
		}
		for _, engine := range []string{"claude", "codex", "pi", "opencode"} {
			cell := filepath.Join(dir, engine)
			if err := os.Mkdir(cell, 0700); err != nil {
				t.Fatal(err)
			}
			old := record
			old.Engine = engine
			old.Argv = append([]string{"/bin/weft"}, liveArgs(engine, model, "/repo")...)
			old.Reason = "home_state_changed"
			if err := writeJSON(filepath.Join(cell, "foreground.json"), old); err != nil {
				t.Fatal(err)
			}
		}
		observation := filepath.Join(t.TempDir(), "observed.json")
		if err := os.WriteFile(observation, []byte(`{"observation":"fixture mtime scan","changes":[{"path":"auth.json","change":"modified"},{"path":"runtime/maintenance/index.json","change":"modified"}]}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := run(t.Context(), []string{"matrix", "--evidence", dir, "--observed-changes", observation}, io.Discard); err != nil {
			t.Fatal(err)
		}
		var matrix evidenceMatrix
		if err := readMatrixInput(filepath.Join(dir, "matrix.json"), &matrix); err != nil {
			t.Fatal(err)
		}
		if matrix.Complete || matrix.Rows[0].Foreground != "PASS" || matrix.Rows[1].Foreground != "PASS" ||
			matrix.HomeInvariant.Verdict != "NOT VERIFIED" || matrix.HomeInvariant.Reason != "shared_host_journal" ||
			matrix.HomeInvariant.Source != "recorded_observation" {
			t.Fatalf("unexpected rerendered matrix: %+v", matrix)
		}
		text, err := os.ReadFile(filepath.Join(dir, "matrix.md"))
		if err != nil || !strings.Contains(string(text), "recorded changed-path observation (no manifest)") ||
			!strings.Contains(string(text), "fixture mtime scan") {
			t.Fatalf("recorded provenance missing: %v", err)
		}
	})
	t.Run("credentials_block_pass", func(t *testing.T) {
		report.Engines[0].Credentials.Status = unverified
		matrix := buildMatrix(report, map[string]foregroundRecord{"claude": record}, compareHome(nil, nil))
		if matrix.Complete || matrix.Rows[0].Foreground != "NOT VERIFIED" {
			t.Fatalf("unready preflight passed: %+v", matrix)
		}
	})
}

func TestTerminalEvidence(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "proof repo")
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	runID := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	result := fmt.Sprintf("result=validated repository=%q ref=%q base=%q head=%q\n",
		filepath.Join(repo, ".git"), "refs/heads/result", base, head)
	terminal := fmt.Sprintf("outcome=completed exit_code=0 run=%q placement=adhoc provider_terminal=confirmed report_kind=%q\n", runID, "complete")
	outcome, id, ref, valid := terminalEvidence("fixture engine text\n"+result+terminal, repo, 0)
	if !valid || outcome != "completed" || id != runID || ref.Head != head {
		t.Fatalf("success evidence rejected: %s %s %+v %t", outcome, id, ref, valid)
	}
	for _, out := range []string{terminal, terminal + result + terminal, result + terminal + "trailing engine text\n"} {
		if _, _, _, ok := terminalEvidence(out, repo, 0); ok {
			t.Fatal("accepted incomplete or ambiguous evidence")
		}
	}
	failure := `outcome=refused exit_code=2 run="" placement=adhoc provider_terminal=none report_kind=""`
	if state, id, _, ok := terminalEvidence(failure, repo, 2); !ok || state != "refused" || id != "" {
		t.Fatal("pre-admission refusal was not captured")
	}
}

func TestStampedVersionAcceptsMakeBuildStamps(t *testing.T) {
	for _, v := range []string{
		"weft version core/v0.2.0-219-gfc9783467",
		"weft version core/v0.2.0-219-gfc9783467-dirty",
		"weft version v0.8.0",
		"weft version fc9783467",
	} {
		if !stampedVersion.MatchString(v) {
			t.Errorf("rejected stamped version %q", v)
		}
	}
	for _, v := range []string{"weft version ", "weft version dev", "weft version /v0.2.0", "version core/v0.2.0"} {
		if stampedVersion.MatchString(v) {
			t.Errorf("accepted unstamped version %q", v)
		}
	}
}

func TestPoolArgsOnlyMatchesQueueConsumers(t *testing.T) {
	for _, args := range [][]string{{"worker", "start"}, {"-v", "worker", "start", "--quiet"}, {"worker", "--verbose", "start"}} {
		if !poolArgs(args) {
			t.Errorf("missed queue consumer %q", args)
		}
	}
	for _, args := range [][]string{{"worker", "register", "--tenant", "x"}, {"worker", "list"}, {"worker", "liveness"}, {"tasks", "dispatch", "--placement", "adhoc"}, {"mcp"}, {}} {
		if poolArgs(args) {
			t.Errorf("treated %q as a queue consumer", args)
		}
	}
}
