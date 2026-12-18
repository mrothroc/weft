//go:build darwin || linux

package dispatch_test

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
)

const disabledPushDiagnostic = "fatal: transport 'weft-disabled-push' not allowed"

func TestAdhocEnginePushesToTemporaryGitFixture(t *testing.T) {
	evidence := newAdhocPushEvidence(t)
	root, _, _, _, deps := adhocFixture(t, false)
	fixtureGit(t, root, "remote", "add", "origin", newAdhocPushBareRemote(t, evidence))

	out, dispatchErr := runAdhocPushEngine(t, deps, evidence, `
temp=${TMPDIR:-/tmp}
fixture=$(mktemp -d "${temp%/}/weft-push-fixture.XXXXXX")
trap 'rm -rf -- "$fixture"' EXIT
git init -q --initial-branch=main "$fixture/source"
git init -q --bare "$fixture/bare.git"
cd "$fixture/source"
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false \
    commit --allow-empty -qm fixture
git config push.default current
git remote add origin "$fixture/bare.git"
record_push origin
git rev-parse --verify HEAD > "${0%/*}/fixture-head"
git --git-dir="$fixture/bare.git" rev-parse --verify refs/heads/main > "${0%/*}/bare-head"
`)
	status, output := readAdhocPushResult(t, evidence, dispatchErr)
	if status != "0" {
		t.Fatalf("fixture push exited %s: %s", status, output)
	}
	want := readAdhocPushEvidence(t, evidence, "fixture-head")
	if got := readAdhocPushEvidence(t, evidence, "bare-head"); got == "" || got != want {
		t.Fatalf("bare fixture refs/heads/main = %q, want fixture HEAD %q", got, want)
	}
	requireAdhocPushRunComplete(t, out, dispatchErr)
}

func TestAdhocEngineRefusesWorkspacePushes(t *testing.T) {
	for _, name := range []string{"configured_file", "configured_https", "literal_file", "late_remote"} {
		t.Run(name, func(t *testing.T) {
			evidence := newAdhocPushEvidence(t)
			root, _, _, _, deps := adhocFixture(t, false)
			target := "origin"
			var bare, setup string
			if name == "configured_https" {
				fixtureGit(t, root, "remote", "add", "origin", "https://example.invalid/fixture.git")
				installPrivateRemoteFixtureGit(t, "exit 0") // Empty, stable host ls-remote advertisement.
				executortest.WriteFakeEngine(t, filepath.Join(evidence, "git-remote-https"), `#!/bin/sh
: > "${0%/*}/https-invoked"
exit 99
`)
				setup = "export GIT_EXEC_PATH=\"${0%/*}\"\n"
			} else {
				bare = newAdhocPushBareRemote(t, evidence)
				remote := (&url.URL{Scheme: "file", Path: bare}).String()
				fixtureGit(t, root, "remote", "add", "origin", remote)
				switch name {
				case "literal_file":
					target = remote
				case "late_remote":
					target = "late"
					t.Setenv("FIXTURE_ADHOC_PUSH_LATE_URL", remote)
					setup = `git remote add late "$FIXTURE_ADHOC_PUSH_LATE_URL"
trap 'git remote remove late' EXIT
`
				}
			}
			t.Setenv("FIXTURE_ADHOC_PUSH_TARGET", target)
			_, dispatchErr := runAdhocPushEngine(t, deps, evidence, setup+`
record_push "$FIXTURE_ADHOC_PUSH_TARGET" HEAD:refs/heads/push-attempt || :
`)
			// Check refusal at the destination, independently of the runner's
			// later process census and terminal reporting.
			status, output := readAdhocPushResult(t, evidence, dispatchErr)
			if status != "128" || !strings.Contains(output, disabledPushDiagnostic) {
				t.Errorf("workspace push exited %s with %q, want exit 128 and %q", status, output, disabledPushDiagnostic)
			}
			if bare != "" {
				if refs := fixtureGit(t, bare, "for-each-ref", "--format=%(refname)"); refs != "" {
					t.Errorf("bare destination received refs: %s", refs)
				}
			} else if _, err := os.Stat(filepath.Join(evidence, "https-invoked")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("HTTPS transport must never start: marker stat returned %v", err)
			}
		})
	}
}

func newAdhocPushEvidence(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	evidence, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return evidence
}

func newAdhocPushBareRemote(t *testing.T, evidence string) string {
	t.Helper()
	bare := filepath.Join(evidence, "outside.git")
	// `git init --bare` creates the repository at bare, not at the cwd, so the
	// maintenance config is written to bare.
	fixtureGit(t, evidence, "init", "-q", "--bare", bare)
	fixtureGitDisableBackgroundMaintenance(t, bare)
	return bare
}

func runAdhocPushEngine(t *testing.T, deps dispatch.Deps, evidence, body string) (dispatch.DispatchOutcome, error) {
	t.Helper()
	binary := filepath.Join(evidence, "pi")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
cat >/dev/null
printf 'fixture stage\n' >> result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false \
    -c core.hooksPath=/dev/null -c maintenance.auto=false commit -qam fixture
record_push() {
    status=0
    git push "$@" > "${0%/*}/push.log" 2>&1 || status=$?
    printf '%s\n' "$status" > "${0%/*}/push.status"
    return "$status"
}
`+body+executortest.PiStreamScript(executortest.PiSuccess("fixture complete")))
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("fixture", pi.NewAdapterFactory(nil))
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture", BinaryPath: binary, MaxConcurrent: 1, EnvAllowlist: []string{"PATH", "TMPDIR", "FIXTURE_ADHOC_PUSH_TARGET", "FIXTURE_ADHOC_PUSH_LATE_URL"}}}); err != nil {
		t.Fatal(err)
	}
	deps.Adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	return dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
}

func readAdhocPushResult(t *testing.T, evidence string, dispatchErr error) (status, output string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(evidence, "push.status"))
	if err != nil {
		t.Fatalf("engine did not record a push attempt: %v (dispatch: %v)", err, dispatchErr)
	}
	return strings.TrimSpace(string(data)), readAdhocPushEvidence(t, evidence, "push.log")
}

func readAdhocPushEvidence(t *testing.T, evidence, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(evidence, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func requireAdhocPushRunComplete(t *testing.T, out dispatch.DispatchOutcome, err error) {
	t.Helper()
	if err != nil || out.Observation == nil || !out.Observation.Terminal.Confirmed || out.Observation.Terminal.Kind != executor.TerminalReportComplete || out.Result == nil || out.Result.HeadCommit == "" {
		t.Fatalf("expected confirmed completion with a retained result: %v (result: %+v)", err, out.Result)
	}
}
