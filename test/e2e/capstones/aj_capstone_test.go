package capstones

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const (
	// ajCapstoneTaskID is the capstone's own task; it is dropped from the arm set.
	ajCapstoneTaskID = "1000000000000002"
	// ajReleaseID is release AJ.
	ajReleaseID = "1000000000000001"
	// ajAbsentPluginName is a plugin name that cannot resolve in the hermetic
	// root. Arm 3 asserts the absent outcome on it. The bundled weft-local is
	// discovery-selected, so this synthetic name is the only reliable absent
	// target; naming it here makes the choice auditable.
	ajAbsentPluginName = "aj-absent-plugin-1000000000000002"
	// ajGeneratedMarker is what the shipped generated-region marker is called.
	ajGeneratedMarker = "weft:generated"
)

// ajKind classifies an arm for the control run.
type ajKind string

const (
	ajBehaviourChanging ajKind = "B" // must FAIL on the merge-base
	ajRatifying         ajKind = "R" // new artifact must be ABSENT/SILENT on the merge-base
)

// ajArm is one landed fix's boundary proof.
type ajArm struct {
	Order string // "01".."11", the subtest prefix; a fact about the release, not the code
	Kind  ajKind
	Run   func(t *testing.T, h e2eutil.CapstoneHost)
}

// ajManifest is the frozen, synthetic-id snapshot in testdata/aj/release_tasks.json.
type ajManifest struct {
	Schema     int `json:"schema"`
	Provenance struct {
		ReleaseID   string `json:"release_id"`
		Command     string `json:"command"`
		GeneratedAt string `json:"generated_at"`
	} `json:"provenance"`
	Tasks []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"tasks"`
}

func (m ajManifest) has(id string) bool {
	for _, t := range m.Tasks {
		if t.ID == id {
			return true
		}
	}
	return false
}

func (m ajManifest) name(id string) string {
	for _, t := range m.Tasks {
		if t.ID == id {
			return t.Name
		}
	}
	return ""
}

func ajLoadManifest(t *testing.T, repo string) ajManifest {
	t.Helper()
	path := filepath.Join(repo, "test", "e2e", "testdata", "aj", "release_tasks.json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("instrument failure: read release manifest %s: %v", path, err)
	}
	var m ajManifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("instrument failure: parse %s: %v", path, err)
	}
	if m.Schema != 1 {
		t.Fatalf("instrument failure: manifest schema = %d, want 1 (%s)", m.Schema, path)
	}
	if m.Provenance.ReleaseID != ajReleaseID {
		t.Fatalf("instrument failure: manifest release_id = %q, want %q (%s)", m.Provenance.ReleaseID, ajReleaseID, path)
	}
	if len(m.Tasks) == 0 {
		t.Fatalf("instrument failure: manifest has no tasks (%s)", path)
	}
	return m
}

// TestAJCapstone is the AJ release capstone.
//
// Every arm runs against ONE binary and one hermetic root. The arm set and its
// size are derived from the release manifest, so a newly released task with no
// arm fails this test by name.
func TestAJCapstone(t *testing.T) {
	started := time.Now()
	t.Cleanup(func() {
		elapsed := time.Since(started).Seconds()
		// Wall-clock is REPORTED, always. AJ deliberately imposes no fixed
		// bound: the honest bound depends on the machine and on whether
		// WEFT_CAPSTONE_BINARY is set, and a wrong bound is a flake source.
		// The measured value belongs in the PR body.
		t.Logf("AJ total wall-clock including fixture cleanup: %.3fs", elapsed)
	})

	h := e2eutil.ResolveCapstoneBinary(t)
	if out, err := goVersionM(t, h.Binary); err == nil {
		t.Logf("AJ instrument binary %s\n%s", h.Binary, out)
	} else {
		t.Logf("AJ instrument binary %s (go version -m failed: %v)", h.Binary, err)
	}

	m := ajLoadManifest(t, h.Repo)
	arms := ajArmRegistry()

	// Derive the arm set: every release task except the capstone itself.
	var want []string
	for _, task := range m.Tasks {
		if task.ID == ajCapstoneTaskID {
			continue
		}
		want = append(want, task.ID)
	}
	if len(want) == 0 {
		t.Fatalf("instrument failure: release %s has only the capstone task", ajReleaseID)
	}

	// (1) LOUD coverage failure, naming EVERY uncovered id with its task name.
	var missing []string
	for _, id := range want {
		if _, ok := arms[id]; !ok {
			missing = append(missing, fmt.Sprintf("AJ capstone has no arm for task %s (%q)", id, m.name(id)))
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("release %s coverage incomplete:\n  %s", ajReleaseID, strings.Join(missing, "\n  "))
	}

	// (2) The other direction: a registered arm whose task is not in the release
	// (moved/renamed release) is also a stale registry.
	var orphaned []string
	for id := range arms {
		if !m.has(id) {
			orphaned = append(orphaned, fmt.Sprintf("AJ arm for task %s has no entry in release %s", id, ajReleaseID))
		}
	}
	if len(orphaned) > 0 {
		sort.Strings(orphaned)
		t.Fatalf("arm registry does not match release %s:\n  %s", ajReleaseID, strings.Join(orphaned, "\n  "))
	}

	t.Logf("AJ capstone covers %d release tasks (%d arms derived from release %s)",
		len(m.Tasks), len(want), ajReleaseID)

	ran := map[string]bool{}
	for _, id := range want {
		arm := arms[id]
		name := fmt.Sprintf("%s_%s", arm.Order, id)
		pass := t.Run(name, func(t *testing.T) {
			ran[id] = true
			arm.Run(t, h)
		})
		if ran[id] {
			t.Logf("AJ verdict %s kind=%s pass=%t", name, arm.Kind, pass)
		} else {
			t.Logf("AJ verdict %s NOT_RUN (test filter)", name)
		}
	}
	if len(ran) == len(want) {
		ajCrossArmChecks(t, h)
	}
}

// goVersionM runs `go version -m <binary>` so the control run is tied to a
// revision rather than a path (docs/architecture/e2e-capstones.md).
func goVersionM(t *testing.T, binary string) (string, error) {
	t.Helper()
	out, err := ajExec(t, "", nil, 15*time.Second, "go", "version", "-m", binary)
	if err != nil {
		return "", err
	}
	return out.stdout, nil
}

// ajArmRegistry maps a release task id to its arm. It is the ONE place a task id
// appears next to its proof.
func ajArmRegistry() map[string]ajArm {
	return map[string]ajArm{
		// --- behaviour-changing ---------------------------------------------
		"1000000000000003": {Order: "01", Kind: ajBehaviourChanging, Run: ajArm01DesignScore},
		"1000000000000005": {Order: "03", Kind: ajBehaviourChanging, Run: ajArm03RefusalTokens},
		"1000000000000008": {Order: "06", Kind: ajBehaviourChanging, Run: ajArm06ResumedRunAudits},
		"1000000000000009": {Order: "07", Kind: ajBehaviourChanging, Run: ajArm07CoreSelfContained},
		"1000000000000010": {Order: "08", Kind: ajBehaviourChanging, Run: ajArm08GatedPipelineRecorder},
		"1000000000000011": {Order: "09", Kind: ajBehaviourChanging, Run: ajArm09QueueLeaseReleased},
		"1000000000000012": {Order: "10", Kind: ajBehaviourChanging, Run: ajArm10RedispatchColdSession},
		"1000000000000013": {Order: "11", Kind: ajBehaviourChanging, Run: ajArm11BusyTimeoutContract},
		// --- ratifying -------------------------------------------------------
		"1000000000000004": {Order: "02", Kind: ajRatifying, Run: ajArm02GeneratedDocRegions},
		"1000000000000006": {Order: "04", Kind: ajRatifying, Run: ajArm04AssetScopeLine},
		"1000000000000007": {Order: "05", Kind: ajRatifying, Run: ajArm05CurrencyScope},
	}
}

// ajCrossArmChecks enforces the harness's own hygiene rules once every arm has
// run (mirroring AH's collision matrix gate: it is meaningless on a filtered run).
func ajCrossArmChecks(t *testing.T, h e2eutil.CapstoneHost) {
	t.Helper()
	t.Run("cross_arm_no_state_injection", func(t *testing.T) {
		// AC6: the released state of any store may be INSPECTED by read-only SQL,
		// never INJECTED. Workflow/task state is established through the real CLI
		// and MCP paths (a tier-1 .weft/process.yaml or a project process_name).
		// The capstone's own file necessarily spells these literals (it is the
		// guard), so it is excluded from its own census — otherwise the guard
		// would count itself as a violation.
		if got := ajCountMatches(t, h.Repo, `INSERT INTO task`); got != 0 {
			t.Errorf("AC6 violation: %d INSERT INTO task statement(s) in test/e2e", got)
		}
		if got := ajCountMatches(t, h.Repo, `INSERT INTO task_queue`); got != 0 {
			t.Errorf("AC6 violation: %d INSERT INTO task_queue statement(s) in test/e2e", got)
		}
		t.Logf("AJ cross-arm: no INSERT of task/task_queue state in test/e2e")
	})
}

// ajExec is the local process runner so the capstone does not depend on a
// helper that AJ may have added. Mirrors aeCapstoneRun's contract but without
// fataling: callers decide.
func ajExec(t *testing.T, dir string, env []string, timeout time.Duration, name string, args ...string) (ajCommand, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if env != nil {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return ajCommand{code: -1}, err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		return ajCommand{stdout: stdout.String(), stderr: stderr.String(), code: code}, err
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return ajCommand{stdout: stdout.String(), stderr: stderr.String(), code: -1}, fmt.Errorf("%s %v: timed out after %s", name, args, timeout)
	}
}

// ajCommand is a finished subprocess.
type ajCommand struct {
	stdout string
	stderr string
	code   int
}

func (r ajCommand) combined() string { return r.stdout + r.stderr }

// ajCountMatches counts literal occurrences of needle across test/e2e's Go
// files, EXCLUDING the capstone's own files (which spell the forbidden literals
// as the guard itself). The exclusion is what makes the census meaningful; a
// guard that counts its own source always reports a violation.
func ajCountMatches(t *testing.T, repo, needle string) int {
	t.Helper()
	files := ajHarnessGoFiles(t, repo)
	count, scanned := 0, 0
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), "aj_capstone") {
			continue
		}
		scanned++
		body, err := os.ReadFile(filepath.Join(repo, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		count += strings.Count(string(body), needle)
	}
	if scanned == 0 {
		t.Fatalf("instrument failure: census scanned zero files for %q", needle)
	}
	return count
}

func ajArm03RefusalTokens(t *testing.T, h e2eutil.CapstoneHost) {
	root := aeCapstoneRoot(t)

	// (a) install --check-assets with NO managed index.
	installCmd, _ := ajExec(t, root, aeCapstoneEnv(root, "/usr/bin:/bin"),
		60*time.Second, h.Binary, "install", "--check-assets", "--client", "claude-code")
	installOut := installCmd.combined()
	if installCmd.code != 3 {
		t.Errorf("AJ arm03 task 1000000000000005: install --check-assets exit = %d, want 3\n%s",
			installCmd.code, installOut)
	}
	if !strings.Contains(installOut, "INDEX_ABSENT") {
		t.Errorf("AJ arm03 task 1000000000000005: install --check-assets output does not carry INDEX_ABSENT\n%s", installOut)
	}
	if strings.Contains(installOut, "NOT_INSTALLED") {
		t.Errorf("AJ arm03 task 1000000000000005: install --check-assets still prints NOT_INSTALLED (the merged token AJ split)\n%s", installOut)
	}

	// (b) plugin check for a plugin that is not installed.
	pluginCmd, _ := ajExec(t, root, aeCapstoneEnv(root, "/usr/bin:/bin"),
		60*time.Second, h.Binary, "plugin", "check", ajAbsentPluginName, "--output", "json")
	pluginOut := pluginCmd.combined()
	if pluginCmd.code != 3 {
		t.Errorf("AJ arm03 task 1000000000000005: plugin check exit = %d, want 3\n%s", pluginCmd.code, pluginOut)
	}
	if !strings.Contains(pluginOut, "PLUGIN_ABSENT") {
		t.Errorf("AJ arm03 task 1000000000000005: plugin check output does not carry PLUGIN_ABSENT\n%s", pluginOut)
	}
	if strings.Contains(pluginOut, "NOT_INSTALLED") {
		t.Errorf("AJ arm03 task 1000000000000005: plugin check still prints NOT_INSTALLED (the merged token AJ split)\n%s", pluginOut)
	}

	// (c) The boundary that matters: the two tokens are DISTINCT.
	if strings.Contains(installOut, "PLUGIN_ABSENT") || strings.Contains(pluginOut, "INDEX_ABSENT") {
		t.Errorf("AJ arm03 task 1000000000000005: the two surfaces do not carry distinct tokens\ninstall=%s\nplugin=%s",
			installOut, pluginOut)
	}
	t.Logf("AJ arm03 task 1000000000000005: install token=INDEX_ABSENT exit=3; plugin token=PLUGIN_ABSENT exit=3")
}

func ajArm04AssetScopeLine(t *testing.T, h e2eutil.CapstoneHost) {
	root := aeCapstoneRoot(t)
	cmd, _ := ajExec(t, root, aeCapstoneEnv(root, "/usr/bin:/bin"),
		60*time.Second, h.Binary, "install", "--check-assets", "--client", "claude-code")
	out := cmd.combined()

	// The pre-existing comparison line is UNCHANGED — this is the additive claim.
	const comparison = "comparison=active plugin assets visible to this binary; repository/latest-release currency not checked"
	if !strings.Contains(out, comparison) {
		t.Errorf("AJ arm04 task 1000000000000006: the pre-existing comparison= line is gone\n%s", out)
	}

	// The new scope line: all five fields, exact literals.
	fields := map[string]string{
		"reference":  "binary-active-plugins",
		"provenance": "this-process",
		"currency":   "not_evaluated",
		"reason":     "not_in_scope",
	}
	line := ajFindLineWithFields(out, "reference=", "provenance=", "currency=", "reason=", "binary_stamp=")
	if line == "" {
		t.Fatalf("AJ arm04 task 1000000000000006: no scope line with all five fields\n%s", out)
	}
	got := ajParseKVLine(line)
	for key, want := range fields {
		if got[key] != want {
			t.Errorf("AJ arm04 task 1000000000000006: scope line %s = %q, want %q", key, got[key], want)
		}
	}
	if stamp := got["binary_stamp"]; stamp != "present" && stamp != "absent" {
		t.Errorf("AJ arm04 task 1000000000000006: binary_stamp = %q, want present|absent", stamp)
	}
	t.Logf("AJ arm04 task 1000000000000006 scope line: %s", line)
}

func ajArm05CurrencyScope(t *testing.T, h e2eutil.CapstoneHost) {
	root := aeCapstoneRoot(t)
	// The MCP session uses the same selected host as the CLI arms.
	s := e2eutil.StartMCPWithBinary(t, h.Binary, filepath.Join(root, ".weft", "sdlc.db"), root,
		"WEFT_CAPSTONE_AJ=1")

	raw := s.CallTool("docs", map[string]any{"action": "get", "topic": "platform-overview"})
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("AJ arm05 task 1000000000000007: unmarshal tools/call result: %v", err)
	}
	if result.IsError {
		t.Fatalf("AJ arm05 task 1000000000000007: docs get was refused: %+v", result)
	}
	// An admitted call carries the document body PLUS the freshness envelope.
	if len(result.Content) != 2 {
		t.Fatalf("AJ arm05 task 1000000000000007: content blocks = %d, want 2 (document + freshness envelope)",
			len(result.Content))
	}

	var envelope struct {
		Freshness map[string]any `json:"daemon_freshness"`
	}
	if err := json.Unmarshal([]byte(result.Content[1].Text), &envelope); err != nil {
		t.Fatalf("AJ arm05 task 1000000000000007: envelope block is not JSON: %v\n%s", err, result.Content[1].Text)
	}
	if envelope.Freshness == nil {
		t.Fatalf("AJ arm05 task 1000000000000007: block[1] has no daemon_freshness object\n%s", result.Content[1].Text)
	}

	// (a) the key exists (absent on the merge-base).
	scope, ok := envelope.Freshness["currency_scope"]
	if !ok {
		t.Fatalf("AJ arm05 task 1000000000000007: daemon_freshness has no currency_scope key; keys=%v",
			sortedKeys(envelope.Freshness))
	}
	// (b) the token is in the closed set.
	token, _ := scope.(string)
	switch token {
	case "source_revision", "image_identity", "not_assessed":
	default:
		t.Errorf("AJ arm05 task 1000000000000007: currency_scope = %q, want one of source_revision|image_identity|not_assessed", token)
	}
	// (c) key-set stability: currency_scope and currency_notice are ALWAYS present,
	// so a consumer that switches on the key set does not see a shifting shape.
	if _, ok := envelope.Freshness["currency_notice"]; !ok {
		t.Errorf("AJ arm05 task 1000000000000007: daemon_freshness has no currency_notice key; keys=%v",
			sortedKeys(envelope.Freshness))
	}
	// (d) `reason` is a TOKEN, never prose. commit e21a59fe kept the publication
	// sentence in currency_notice and deliberately left reason a pure token
	// vocabulary, so a consumer can switch on it. This pins that field-discipline
	// half of the fix: the machine field must not absorb the human sentence.
	if reason, _ := envelope.Freshness["reason"].(string); reason != "" {
		if strings.ContainsAny(reason, " \t\n") {
			t.Errorf("AJ arm05 task 1000000000000007: reason = %q contains whitespace; reason is a token field and the "+
				"prose belongs in currency_notice", reason)
		}
	}
	// (e) Content[0] is the document body and is not the envelope.
	if strings.Contains(result.Content[0].Text, "daemon_freshness") {
		t.Errorf("AJ arm05 task 1000000000000007: the freshness envelope was folded into Content[0]; the document-body contract forbids it")
	}
	t.Logf("AJ arm05 task 1000000000000007: currency_scope=%q currency_notice=%q reason=%q freshness=%v",
		token, envelope.Freshness["currency_notice"], envelope.Freshness["reason"], envelope.Freshness["freshness"])
}

func ajArm08GatedPipelineRecorder(t *testing.T, _ e2eutil.CapstoneHost) {
	// (a) The core port exists (it does at 819ef99b; asserted so a future
	// removal cannot silently make the reflection assertion vacuous).
	recorderType := reflect.TypeOf((*executor.GateEvaluationRecorder)(nil)).Elem()
	if recorderType.Kind() != reflect.Interface {
		t.Fatalf("AJ arm08 task 1000000000000010: executor.GateEvaluationRecorder is not an interface (%s)", recorderType.Kind())
	}
	if recorderType.NumMethod() == 0 {
		t.Fatalf("AJ arm08 task 1000000000000010: executor.GateEvaluationRecorder is empty; the assertion would be vacuous")
	}

	// (b) LocalTaskSource declares the method, by name (compiles on the merge-base).
	pointerType := reflect.TypeOf(&scheduler.LocalTaskSource{})
	method, ok := pointerType.MethodByName("RecordGateEvaluation")
	if !ok {
		t.Fatalf("AJ arm08 task 1000000000000010: *scheduler.LocalTaskSource does not declare RecordGateEvaluation; "+
			"the gated_pipeline path cannot record a disposition (methods=%v)", sortedMethodNames(pointerType))
	}
	// (c) The signature matches the core port exactly — one recorder shape.
	// reflect's Method.Type on a pointer receiver includes the receiver itself
	// (func(*T, ctx, record) error), while the interface method does not
	// (func(ctx, record) error), so compare the parameter and result shape with
	// the receiver dropped rather than the raw string.
	want, _ := recorderType.MethodByName("RecordGateEvaluation")
	gotType := method.Type
	if gotType.NumIn() < 1 || gotType.NumIn()-1 != want.Type.NumIn() {
		t.Errorf("AJ arm08 task 1000000000000010: RecordGateEvaluation has %d params (incl. receiver), want %d + receiver",
			gotType.NumIn(), want.Type.NumIn()+1)
	} else {
		for i := 1; i < gotType.NumIn(); i++ {
			if gotType.In(i) != want.Type.In(i-1) {
				t.Errorf("AJ arm08 task 1000000000000010: RecordGateEvaluation param %d = %s, want %s",
					i-1, gotType.In(i), want.Type.In(i-1))
			}
		}
	}
	if gotType.NumOut() != want.Type.NumOut() {
		t.Errorf("AJ arm08 task 1000000000000010: RecordGateEvaluation returns %d values, want %d",
			gotType.NumOut(), want.Type.NumOut())
	} else {
		for i := 0; i < gotType.NumOut(); i++ {
			if gotType.Out(i) != want.Type.Out(i) {
				t.Errorf("AJ arm08 task 1000000000000010: RecordGateEvaluation result %d = %s, want %s",
					i, gotType.Out(i), want.Type.Out(i))
			}
		}
	}
	// (d) And the type satisfies the port.
	if !pointerType.Implements(recorderType) {
		t.Fatalf("AJ arm08 task 1000000000000010: *scheduler.LocalTaskSource does not implement executor.GateEvaluationRecorder")
	}

	// (e) FAIL-CLOSED: with no recorder wired the method must return a non-nil
	// error. A nil return is read by core/executor as "the disposition is durably
	// recorded", which would make the audit gap invisible rather than broken.
	// The zero-value receiver is exactly "no recorder wired" and is used for that
	// reason: it does not depend on any AJ-introduced constructor arity.
	var source scheduler.LocalTaskSource
	out := method.Func.Call([]reflect.Value{
		reflect.ValueOf(&source),
		reflect.ValueOf(t.Context()),
		reflect.Zero(reflect.TypeOf(executor.GateEvaluationRecord{})),
	})
	if len(out) != 1 {
		t.Fatalf("AJ arm08 task 1000000000000010: RecordGateEvaluation returned %d values, want 1", len(out))
	}
	if out[0].IsNil() {
		t.Fatalf("AJ arm08 task 1000000000000010: RecordGateEvaluation returned nil with no recorder wired; it must FAIL CLOSED")
	}
	t.Logf("AJ arm08 task 1000000000000010: LocalTaskSource implements the port and fails closed: %v", out[0].Interface())
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedMethodNames(t reflect.Type) []string {
	out := make([]string, 0, t.NumMethod())
	for i := 0; i < t.NumMethod(); i++ {
		out = append(out, t.Method(i).Name)
	}
	sort.Strings(out)
	return out
}

// ajFindLineWithFields returns the first line of out containing every marker.
func ajFindLineWithFields(out string, markers ...string) string {
	for _, line := range strings.Split(out, "\n") {
		all := true
		for _, m := range markers {
			if !strings.Contains(line, m) {
				all = false
				break
			}
		}
		if all {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// ajParseKVLine parses `k=v k=v` pairs, dropping surrounding quotes.
func ajParseKVLine(line string) map[string]string {
	out := map[string]string{}
	for _, field := range strings.Fields(line) {
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		out[k] = strings.Trim(v, `"`)
	}
	return out
}
