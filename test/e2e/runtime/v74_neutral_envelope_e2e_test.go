package runtime

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// v74NeutralEnvelopeFixtureDir is the on-disk testdata directory holding the
// golden text + JSON outputs the integration test compares against.
var v74NeutralEnvelopeFixtureDir = filepath.Join(e2eutil.FindRepoRoot(), "test/e2e/testdata/v74-neutral-envelope")

// v74NeutralEnvelopePathToken is the placeholder substituted for the
// per-run tmp dir prefix when comparing CLI output against the golden
// fixture. The CLI emits the absolute path of every file it reviewed, so
// fixtures cannot be stored verbatim — we normalise the tmp prefix to a
// stable token before comparison.
const v74NeutralEnvelopePathToken = "<TMPDIR>"

// TestV74NeutralEnvelope_CodeReviewE2E is the walking-skeleton integration
// verification for the neutral-envelope extraction stack. See the file header
// for context.
//
// What this proves end-to-end:
//
//   - Plugin runtime: the local code-review pipeline
//     (plugins/weft-local/gates/code + plugins/weft-local/review) executes
//     against the user-supplied files.
//
//   - Host service: internal/service/gate.go runs the gate and returns a
//     coreresult.Result envelope; the CLI consumes it without reaching into
//     rich plugin DTOs.
//
//   - CLI output: the plugin proxy forwards the plugin-owned code-review
//     result without importing review DTOs into internal/cli.
//
// The whole flow happens inside one subprocess invocation of the real
// `weft code review` command — no in-process mocks, no plugin stubs.
func TestV74NeutralEnvelope_CodeReviewE2E(t *testing.T) {
	// An earlier code-review CLI migration regressed the in-process
	// gate service wiring: post-migration the plugin proxy dispatches to
	// plugins/weft-local/tools/code.go which returns
	//   TOOL_ERROR: Code review unavailable: gate service not configured.
	// because the plugin runtime no longer initializes the host gate
	// service the static code.go used to construct directly.
	// Later fixed by host-side gate-service wiring in internal/app.

	if runtime.GOOS == "windows" {
		// The fixture stores POSIX-style path tokens; on Windows the CLI
		// emits the same paths but with backslashes. The walking-skeleton
		// scope does not require Windows coverage — the underlying byte-
		// compat baseline already locks the formatter behaviour. Skip
		// instead of forking the fixture.
		t.Skip("walking-skeleton fixture uses POSIX paths; Windows is covered by review_envelope_baseline_test.go")
	}

	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")

	// weft code review post-migration dispatches through
	// pluginproxy, which needs a live plugin transport wired by
	// registerStartupPluginCommands. That wiring requires a .weft
	// directory at projectRoot to load config. Create a minimal
	// basic-mode config so the proxy gets its live transport.
	// See the plugin command migration spec in docs/specs for context on the "weft code review without a project dir" UX work.
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"basic"}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	// Build a deterministic two-file Go project: a source file with a TODO
	// comment (triggers a Code Quality finding) and its companion test
	// file (suppresses the Testing finding so the output is stable).
	helloPath := filepath.Join(tmpDir, "hello.go")
	helloTestPath := filepath.Join(tmpDir, "hello_test.go")
	if err := os.WriteFile(helloPath, []byte(v74HelloGo), 0o644); err != nil {
		t.Fatalf("write hello.go: %v", err)
	}
	if err := os.WriteFile(helloTestPath, []byte(v74HelloTestGo), 0o644); err != nil {
		t.Fatalf("write hello_test.go: %v", err)
	}

	t.Run("json_output_matches_fixture", func(t *testing.T) {
		stdout, stderr, err := e2eutil.RunCLIInDir(t, db, tmpDir,
			"code", "review",
			"--files", helloPath+","+helloTestPath,
			"--guidance", "Review the deterministic e2e fixture",
		)
		if err != nil {
			t.Fatalf("weft code review json failed: %v\nstdout=%q\nstderr=%q", err, stdout, stderr)
		}

		assertNoGateServiceWiringError(t, stderr)
		assertV74ReviewPayloadMatchesFixture(t, stdout, tmpDir)
	})

	t.Run("retired_format_flag_is_refused", func(t *testing.T) {
		stdout, stderr, err := e2eutil.RunCLIInDir(t, db, tmpDir,
			"code", "review",
			"--files", helloPath+","+helloTestPath,
			"--guidance", "Review the deterministic e2e fixture",
			"--format", "text",
		)
		if err == nil || !strings.Contains(stderr, "unknown flag: --format") {
			t.Fatalf("expected nonzero named format refusal: err=%v stdout=%q stderr=%q", err, stdout, stderr)
		}
	})

	// Sub-test: re-run the purity guards as part of integration acceptance.
	// This is the explicit "host code does NOT import weft-local review/gate
	// DTOs" check called out in the task's AC #2. The guards live in the
	// repo; we invoke them via the same entry points `make check` uses so
	// any regression that adds a forbidden import is caught here too.
	t.Run("purity_guards", func(t *testing.T) {
		root := e2eutil.FindRepoRoot()

		t.Run("lint_core_purity_imports", func(t *testing.T) {
			script := filepath.Join(root, "internal", "scripts", "lint-core-purity-imports")
			cmd := exec.Command(script)
			cmd.Dir = root
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("lint-core-purity-imports failed: %v\noutput:\n%s", err, out)
			}
			// The script prints "core-purity imports OK" on success — we
			// assert it so a silent-pass regression (script becomes a
			// no-op) is caught here too.
			if !strings.Contains(string(out), "core-purity imports OK") {
				t.Errorf("lint-core-purity-imports did not report OK; output:\n%s", out)
			}
		})

		t.Run("pending_allowlist_internal_cli_and_service", func(t *testing.T) {
			// Re-run the pending-fail gate that snapshots the
			// remaining weft-local imports under internal/service +
			// internal/cli. A new offending import here would fail the
			// gate; the integration test surfaces the failure as part
			// of the acceptance contract.
			cmd := exec.Command("go", "test",
				"./tools/lint-core-purity",
				"-run", "^TestPending_(InternalService|InternalCLI)_MatchesAllowlist$",
				"-count=1",
			)
			cmd.Dir = root
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("pending purity gate failed: %v\noutput:\n%s", err, out)
			}
		})
	})
}

// loadV74Fixture reads a golden fixture file from the testdata directory
// adjacent to this test file. Fails the test loudly when the fixture is
// missing — fixtures are checked in alongside the test.
func loadV74Fixture(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(v74NeutralEnvelopeFixtureDir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	return string(data)
}

// normaliseV74TmpDir replaces every absolute reference to the per-run tmp
// directory in s with v74NeutralEnvelopePathToken so the captured CLI
// output can be compared against the checked-in fixture verbatim.
//
// macOS resolves /var to /private/var when reporting absolute paths through
// realpath-using code paths, so we normalise both forms. Without this the
// fixture diff is dominated by /private/ prefix noise on macOS runners.
func normaliseV74TmpDir(s, tmpDir string) string {
	s = strings.ReplaceAll(s, tmpDir, v74NeutralEnvelopePathToken)
	if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil && resolved != tmpDir {
		s = strings.ReplaceAll(s, resolved, v74NeutralEnvelopePathToken)
	}
	// macOS-specific: T_TMPDIR maps to /var/folders/... but realpath maps
	// to /private/var/folders/... — handle the case where the symlink
	// resolution did not occur explicitly.
	if strings.HasPrefix(tmpDir, "/var/") {
		s = strings.ReplaceAll(s, "/private"+tmpDir, v74NeutralEnvelopePathToken)
	}
	return s
}

// mustParseJSONObject parses s as a JSON object and fails the test with a
// labelled diagnostic when parsing fails or the top-level value is not an
// object. Used so both the captured stdout and the fixture flow through
// identical decode logic.
func mustParseJSONObject(t *testing.T, s, label string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(s)), &obj); err != nil {
		t.Fatalf("parse %s as JSON object: %v\n%s", label, err, s)
	}
	return obj
}

func assertNoGateServiceWiringError(t *testing.T, stderr string) {
	t.Helper()
	if strings.Contains(stderr, "gate service not configured") {
		t.Fatalf("stderr shows missing gate-service wiring: %q", stderr)
	}
}

func assertV74ReviewPayloadMatchesFixture(t *testing.T, stdout, tmpDir string) {
	t.Helper()

	// Normalise the tmp prefix out of the captured output before
	// comparing against the fixture. The CLI emits the absolute path
	// of every file in finding messages and `file` fields; without
	// normalisation the JSON differs across runs.
	gotJSON := normaliseV74TmpDir(stdout, tmpDir)
	wantJSON := loadV74Fixture(t, "code_review_clean.json")

	// Compare via canonical JSON re-marshalling so cosmetic
	// differences (whitespace, key order) do not cause flaky
	// diffs. Both sides must parse as a JSON object with the
	// neutral envelope shape.
	gotObj := mustParseJSONObject(t, gotJSON, "stdout")
	wantObj := mustParseJSONObject(t, wantJSON, "fixture")
	assertNeutralEnvelopeShape(t, gotObj)
	assertV74ReviewProvenance(t, gotObj)
	assertJSONObjectsEqual(t, v74FixtureComparableReviewObject(t, gotObj), wantObj)
}

func assertV74ReviewProvenance(t *testing.T, obj map[string]any) {
	t.Helper()

	raw, err := bundled.FS.ReadFile("staged/weft-local/plugin.yaml")
	if err != nil {
		t.Fatalf("read bundled plugin manifest: %v", err)
	}
	manifest, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatalf("parse bundled plugin manifest: %v", err)
	}
	meta, ok := obj["_meta"].(map[string]any)
	if !ok {
		t.Fatalf("CLI _meta should be an object, got %T", obj["_meta"])
	}
	identity, ok := meta["serving_plugin"].(map[string]any)
	if !ok {
		t.Fatalf("CLI _meta.serving_plugin should be an object, got %T", meta["serving_plugin"])
	}
	for field, want := range map[string]string{
		"id": manifest.Name, "origin": plugin.SourceBundled, "version": manifest.Version,
	} {
		if got := identity[field]; got != want {
			t.Errorf("CLI serving plugin %s = %v, want %q", field, got, want)
		}
	}
	if version, ok := identity["version"].(string); !ok || version == "" {
		t.Errorf("CLI serving plugin version must be non-empty, got %v", identity["version"])
	}
	resolution, ok := obj["path_resolution"].(map[string]any)
	if !ok {
		t.Fatalf("path_resolution should be an object, got %T", obj["path_resolution"])
	}
	for _, field := range []string{"daemon_cwd", "files_resolved_from", "agent_hint"} {
		if _, ok := resolution[field]; !ok {
			t.Errorf("path_resolution missing required field %q; got keys: %v", field, jsonKeys(resolution))
		}
	}
}

func v74FixtureComparableReviewObject(t *testing.T, obj map[string]any) map[string]any {
	t.Helper()

	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("clone review object: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("clone review object: %v", err)
	}

	for _, key := range []string{
		"_meta",
		"advisory_findings",
		"blocking_findings",
		"can_transition",
		"path_resolution",
		"plugin_source",
		"review_root_freshness",
		"summary",
		"verdict",
	} {
		delete(out, key)
	}

	if findings, ok := out["findings"].([]any); ok {
		for _, rawFinding := range findings {
			finding, ok := rawFinding.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"fingerprint", "first_seen", "last_seen", "source_session", "status"} {
				delete(finding, key)
			}
		}
	}

	return out
}

// assertNeutralEnvelopeShape verifies that the JSON object the CLI emitted
// carries the field set the neutral envelope formatter produces. This is the
// structural side of "neutral envelope flows plugin runtime →
// service.GateService → CLI output" — the JSON shape is the contract.
//
// The required fields are the envelope core (status, findings, source,
// disposition) plus the structural declaration local code review makes
// (review_scope, checks_run, content_evaluated). Local review is scoreless,
// so a score field is a regression. A regression that drops one would fail
// this check independently of the fixture diff, giving a clearer error.
func assertNeutralEnvelopeShape(t *testing.T, obj map[string]any) {
	t.Helper()
	for _, field := range []string{"status", "findings", "source", "disposition", "review_scope", "checks_run", "content_evaluated"} {
		if _, ok := obj[field]; !ok {
			t.Errorf("neutral envelope missing required field %q; got keys: %v", field, jsonKeys(obj))
		}
	}
	if v, ok := obj["score"]; ok {
		t.Errorf("structural review envelope carries score=%v, want no score", v)
	}
	if _, ok := obj["findings"].([]any); !ok {
		t.Errorf("findings should be a JSON array, got %T (%v)", obj["findings"], obj["findings"])
	}
}

// assertJSONObjectsEqual compares two JSON objects by re-marshalling each
// with sorted keys (the default for encoding/json on map[string]any) and
// diffing the canonical forms. Keeps the diff focused on real shape
// differences rather than key-order or whitespace noise.
func assertJSONObjectsEqual(t *testing.T, got, want map[string]any) {
	t.Helper()
	gotCanon, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("marshal got: %v", err)
	}
	wantCanon, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("marshal want: %v", err)
	}
	if string(gotCanon) != string(wantCanon) {
		t.Errorf("JSON output diverged from review envelope fixture\n--- want ---\n%s\n--- got ---\n%s",
			wantCanon, gotCanon)
	}
}

// jsonKeys returns the sorted keys of a JSON object for diagnostic output.
func jsonKeys(obj map[string]any) []string {
	out := make([]string, 0, len(obj))
	for k := range obj {
		out = append(out, k)
	}
	return out
}

// v74HelloGo + v74HelloTestGo are the deterministic fixture inputs the
// integration test reviews. The source has a TODO comment so the StaticGate
// emits one Code Quality finding; the test file suppresses the Testing
// "no companion test" finding so the output is reproducible.
const v74HelloGo = `package hello

// TODO: this is a known fixture for integration verification.
func Greet(name string) string {
	return "hello " + name
}
`

const v74HelloTestGo = `package hello

import "testing"

func TestGreet(t *testing.T) {
	if got := Greet("world"); got != "hello world" {
		t.Fatalf("Greet = %q", got)
	}
}
`
