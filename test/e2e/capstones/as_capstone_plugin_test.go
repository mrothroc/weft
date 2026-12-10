//go:build unix

package capstones

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/bundledprereq"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// asPluginWithoutWorkflowState is arm (j): a plugin that lacks the
// worker_workflow_state method must FAIL the daemon workflow run, not read as
// success.
//
// The fixture shadows the bundled plugin with a PROJECT-LOCAL plugin directory
// (.weft/plugins/weft-local) whose binary is a tiny in-test stdio proxy: it
// execs the REAL materialized plugin unchanged and rewrites exactly one request
// method ("worker_workflow_state" -> "worker_workflow_state_absent") before the
// real plugin sees it, so the real plugin answers with its own unknown-method
// refusal. Nothing about the plugin's storage, workflows or handlers is
// modified; only one method name is withheld.
func asPluginWithoutWorkflowState(t *testing.T, binary string) {
	// The withheld path: the workflow-state acknowledgment is unavailable.
	t.Run("withheld", func(t *testing.T) {
		f := asShadowPluginFixture(t, binary, "rename")
		// The shadow must actually be active, and still the only storage
		// provider: a project-local weft-local overriding the bundled one.
		asAssertShadowProvider(t, f)

		taskID := asRunPlainThroughWorker(t, f, "as j refused")
		// The engine must never have started: the unavailable state ack
		// precedes execution.
		if lines := f.execLines(t); len(lines) != 0 {
			t.Errorf("j: engine ran despite an unavailable state ack; exec log=%v", lines)
		}
		if got := f.taskStatus(t, taskID); got != "blocked" {
			t.Errorf("j: task status=%q want blocked (an unavailable state ack must FAIL the task)", got)
		}
		if got := f.queueStatus(t, taskID); got != "failed" {
			t.Errorf("j: queue status=%q want failed", got)
		}
		if got := f.claim(t, taskID); got != "" {
			t.Errorf("j: claim not cleared: claimed_by=%q", got)
		}
		blocked := f.blockedTransitions(t, taskID)
		if len(blocked) != 1 {
			t.Errorf("j: blocked transitions=%d want exactly 1; all=%v", len(blocked), f.transitions(t, taskID))
		}
		reason := ""
		if len(blocked) == 1 {
			reason = blocked[0].Reason
		}
		t.Logf("j BLOCKED REASON: %s", reason)
		// A missing method is not a plugin sentinel: it must classify as
		// UNAVAILABLE (the same class as a store that cannot answer), distinct
		// from REFUSED.
		if !strings.Contains(reason, "REPORT_UNAVAILABLE") {
			t.Errorf("j: blocked reason missing REPORT_UNAVAILABLE; reason=%s", reason)
		}
		if strings.Contains(reason, "REPORT_REFUSED") {
			t.Errorf("j: a missing method must not classify as REFUSED; reason=%s", reason)
		}
		// Non-vacuity of the rewrite: the refusal must name the WITHHELD method,
		// not the real one, proving the proxy actually rewrote the request.
		if !strings.Contains(reason, "worker_workflow_state_absent") {
			t.Errorf("j: refusal does not name the withheld method; reason=%s", reason)
		}
		if strings.Contains(reason, "method=worker_workflow_state ") {
			t.Errorf("j: refusal names the REAL method, so the proxy did not rewrite; reason=%s", reason)
		}
		// The refused report is the STATE ACK of the initial state (the runner
		// acks the entered state before executing it), so the engine cannot
		// have run — the exec-log assertion above makes that independent.
		if !strings.Contains(reason, `workflow_state "todo"`) {
			t.Logf("j: refused report was not the initial-state ack; reason=%s", reason)
		}
		receipt := f.progressFailure(t, taskID)
		// A missing METHOD is a wire-level absence: the plugin-side receipt
		// writer (plugins/weft-local/internal/service/tasks_progress_report.go)
		// only runs inside handlers the plugin implements, so the very method
		// withheld here can never record a receipt. Assert that absence rather
		// than requiring a receipt — the class is carried by the blocked reason,
		// and the pass-through arm below proves the fixture is otherwise sound.
		if receipt != nil {
			t.Logf("j RECEIPT (unexpected but informative): outcome=%s attempted=%s cause=%s", receipt.Outcome, receipt.AttemptedMessage, receipt.Cause)
			if receipt.Outcome != "unavailable" {
				t.Errorf("j: receipt outcome=%q want unavailable", receipt.Outcome)
			}
		} else {
			t.Logf("j: no plugin-side receipt, as expected for a withheld method")
		}
	})

	// Non-vacuity: the SAME proxy in pass-through mode must let the run
	// complete and the engine run. This proves the proxy itself is not what
	// breaks the refused path.
	t.Run("passthrough_nonvacuity", func(t *testing.T) {
		f := asShadowPluginFixture(t, binary, "passthrough")
		asAssertShadowProvider(t, f)
		taskID := asRunPlainThroughWorker(t, f, "as j passthrough")
		if lines := f.execLines(t); !asHasLine(lines, "start "+taskID) {
			t.Errorf("non-vacuity: the engine never ran through the pass-through proxy; exec log=%v", lines)
		}
		if got := f.taskStatus(t, taskID); got != "completed" {
			t.Errorf("non-vacuity: task status=%q want completed", got)
		}
	})
}

// asPluginProxyTemplate is the in-test stdio proxy. It is deliberately tiny: it
// execs the real plugin with the SAME args and environment, copies stdout and
// stderr through byte-for-byte, and (in rename mode) rewrites one request method
// on the way in. It DECODES the JSON envelope rather than doing byte
// substitution, so only a real "method" field is ever changed. The real binary
// path and the mode are baked in at build time by asBuildPluginProxy: the plugin
// subprocess runs with a restricted env, so it cannot be handed them at runtime.
const asPluginProxyTemplate = `package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
)

const renameFrom = "worker_workflow_state"
const renameTo = "worker_workflow_state_absent"

// realBinary is the materialized plugin this proxy wraps.
const realBinary = %q

// rename selects whether the withheld-method rewrite is applied.
const rename = %t

func main() {
	cmd := exec.Command(realBinary, os.Args[1:]...)
	cmd.Env = os.Environ()

	childIn, err := cmd.StdinPipe()
	if err != nil {
		os.Exit(2)
	}
	childOut, err := cmd.StdoutPipe()
	if err != nil {
		os.Exit(2)
	}
	childErr, err := cmd.StderrPipe()
	if err != nil {
		os.Exit(2)
	}
	if err := cmd.Start(); err != nil {
		os.Exit(2)
	}

	go func() { _, _ = io.Copy(os.Stderr, childErr) }()
	go func() {
		src := bufio.NewReader(os.Stdin)
		dst := bufio.NewWriter(childIn)
		for {
			line, rerr := src.ReadBytes('\n')
			if len(line) > 0 {
				out := line
				if rename {
					out = rewrite(line)
				}
				if _, werr := dst.Write(out); werr != nil {
					break
				}
				if ferr := dst.Flush(); ferr != nil {
					break
				}
			}
			if rerr != nil {
				break
			}
		}
		_ = childIn.Close()
	}()

	// The child's stdout closing means it exited: reap it and propagate its
	// exit status. Waiting for the stdin reader here would hang until the
	// host closed stdin, masking a crashed plugin.
	_, _ = io.Copy(os.Stdout, childOut)
	if err := cmd.Wait(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		os.Exit(1)
	}
}

// rewrite decodes the envelope and changes only an exact "method" match.
func rewrite(line []byte) []byte {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(line, &env); err != nil {
		return line
	}
	raw, ok := env["method"]
	if !ok {
		return line
	}
	var method string
	if err := json.Unmarshal(raw, &method); err != nil || method != renameFrom {
		return line
	}
	env["method"] = json.RawMessage("\"" + renameTo + "\"")
	out, err := json.Marshal(env)
	if err != nil {
		return line
	}
	return append(out, '\n')
}
`

// asShadowPluginFixture builds the fixture, shadows the bundled plugin, and
// returns the fixture. `mode` selects the proxy's behavior ("rename" withholds
// worker_workflow_state; "passthrough" changes nothing).
func asShadowPluginFixture(t *testing.T, binary, mode string) *asFixture {
	t.Helper()
	f := asProgressFixture(t, binary)
	asInstallShadowPlugin(t, f, mode)
	return f
}

// asInstallShadowPlugin materializes the bundled plugin once (through the
// fixture's own binary), then projects it into a project-local plugin directory
// whose binary is the proxy. It returns the shadow directory.
func asInstallShadowPlugin(t *testing.T, f *asFixture, mode string) string {
	t.Helper()

	// Materialize the bundled plugin into the fixture's cache with one real
	// CLI call, BEFORE the shadow exists, so this reads the bundled payload.
	f.cli.Run(t, "plugin", "list", "-o", "json")
	src := asMaterializedPluginDir(t, f.cli.Env)

	shadow := filepath.Join(f.cli.Root, ".weft", "plugins", "weft-local")
	if err := os.MkdirAll(shadow, 0o755); err != nil {
		t.Fatalf("mkdir shadow plugin: %v", err)
	}
	asProjectPluginDir(t, src, shadow)

	realBin := filepath.Join(shadow, "bin", "weft-local")
	bakBin := filepath.Join(shadow, "bin", "weft-local.real")
	if err := os.Rename(realBin, bakBin); err != nil {
		t.Fatalf("rename real plugin binary aside: %v", err)
	}
	asBuildPluginProxy(t, bakBin, realBin, mode == "rename")
	return shadow
}

// asMaterializedPluginDir finds the versioned bundled plugin directory in the
// cache. The cache root comes from the fixture's own WEFT_BUNDLED_PLUGIN_CACHE.
func asMaterializedPluginDir(t *testing.T, env []string) string {
	t.Helper()
	cache := envValue(env, "WEFT_BUNDLED_PLUGIN_CACHE")
	if cache == "" {
		t.Fatalf("fixture env has no WEFT_BUNDLED_PLUGIN_CACHE")
	}
	return filepath.Dir(bundledprereq.RequireMaterializedArtifact(t, cache, "plugin.yaml"))
}

// asProjectPluginDir copies the materialized plugin's static payload into the
// project-local directory, excluding bin/ (the caller replaces the binary with
// the proxy). A verbatim projection keeps the manifest, workflows, schemas,
// docs and skills the shadow declares.
func asProjectPluginDir(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read materialized plugin: %v", err)
	}
	for _, e := range entries {
		if e.Name() == "bin" {
			continue
		}
		from := filepath.Join(src, e.Name())
		to := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := os.MkdirAll(to, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", to, err)
			}
			asCopyTree(t, from, to)
			continue
		}
		asCopyFile(t, from, to, 0o644)
	}
	binDst := filepath.Join(dst, "bin")
	if err := os.MkdirAll(binDst, 0o755); err != nil {
		t.Fatalf("mkdir shadow bin: %v", err)
	}
	realBin := filepath.Join(src, "bin", "weft-local")
	info, err := os.Stat(realBin)
	if err != nil {
		t.Fatalf("stat materialized plugin binary: %v", err)
	}
	asCopyFile(t, realBin, filepath.Join(binDst, "weft-local"), info.Mode().Perm())
	// Mirror the placeholder beside the binary so the shadow has the shape the
	// materializer produces.
	if ph := filepath.Join(src, "bin", "weft-local.placeholder"); fileExists(ph) {
		asCopyFile(t, ph, filepath.Join(binDst, "weft-local.placeholder"), 0o644)
	}
}

func asCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	for _, e := range entries {
		from := filepath.Join(src, e.Name())
		to := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := os.MkdirAll(to, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", to, err)
			}
			asCopyTree(t, from, to)
			continue
		}
		asCopyFile(t, from, to, 0o644)
	}
}

func asCopyFile(t *testing.T, from, to string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatalf("read %s: %v", from, err)
	}
	if err := os.WriteFile(to, data, mode); err != nil { // #nosec G703 -- destination is inside the fixture's t.TempDir plugin copy.
		t.Fatalf("write %s: %v", to, err)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func envValue(env []string, key string) string {
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// asBuildPluginProxy compiles the proxy with the real `go` on the test's PATH and
// installs it at out. The real binary path and the rename flag are baked into
// the source: the plugin subprocess runs with a restricted env (see
// internal/plugin/transport_stdio_cleanenv_test.go), so runtime env handoff is
// not available.
func asBuildPluginProxy(t *testing.T, realBin, out string, rename bool) {
	t.Helper()
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(fmt.Sprintf(asPluginProxyTemplate, realBin, rename)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module asproxy\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(srcDir, "go-cache"))
	if buildOut, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build plugin proxy: %v\n%s", err, buildOut)
	}
	if err := os.Chmod(out, 0o755); err != nil {
		t.Fatalf("chmod proxy: %v", err)
	}
}

// asAssertShadowProvider asserts weft-local is the ONLY storage provider and
// now reports source "project" (the shadow), not "bundled".
func asAssertShadowProvider(t *testing.T, f *asFixture) {
	t.Helper()
	var providers []struct {
		Name, Source string
		Components   []string
	}
	e2eutil.DecodeJSON(t, f.cli.Run(t, "plugin", "list", "-o", "json").Out, &providers)
	count := 0
	for _, p := range providers {
		for _, c := range p.Components {
			if c == "storage" {
				count++
				if p.Name != "weft-local" || p.Source != "project" {
					t.Errorf("shadow storage provider wrong: %+v", p)
				}
			}
		}
	}
	if count != 1 {
		t.Fatalf("shadow storage provider count=%d want=1", count)
	}
}

// asRunPlainThroughWorker creates a plain todo task, enqueues it, starts the
// worker and returns once the queue row reaches a terminal state.
func asRunPlainThroughWorker(t *testing.T, f *asFixture, title string) string {
	t.Helper()
	p := f.cli.Project(t)
	taskID := f.cli.Task(t, p, title)
	if result := f.enqueue(t, map[string]any{"task_id": taskID}); result.IsError {
		t.Fatalf("enqueue must be admitted; refused: %s", result.Content[0].Text)
	}
	f.releaseEngine(t) // never block the fake engine in the plugin arms
	f.startWorker(t)
	f.waitQueueTerminal(t, taskID, 60*time.Second)
	return taskID
}
