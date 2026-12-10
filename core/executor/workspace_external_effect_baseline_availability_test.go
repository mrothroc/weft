package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/testutil/gitfake"
)

func baselineGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = localOnlyGitEnv(os.Environ())
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func baselineWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	files, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Root close is cleanup; the fixture write is checked below.
	if err := files.WriteFile(filepath.Base(path), data, mode); err != nil {
		t.Fatal(err)
	}
}

func baselineSource(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "absent-gitconfig"))
	source := filepath.Join(t.TempDir(), "source")
	baselineGit(t, "", "init", "-q", source)
	baselineWrite(t, filepath.Join(source, "answer.txt"), []byte("base\n"), 0600)
	baselineGit(t, source, "add", "answer.txt")
	baselineGit(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	return source
}

// A destination's advertisement is validated without one subprocess per
// reference: the endpoint budget must not scale with a remote's ref count.
// The property is structural (process counts), so a loaded host cannot flake
// it; the elapsed time is logged as a measurement only.
func TestEffectSnapshotValidatesAdvertisedRefsWithoutPerRefProcesses(t *testing.T) {
	const refCount = 2000
	control := effectSnapshotProcesses(t, 1)
	large := effectSnapshotProcesses(t, refCount)
	t.Logf("snapshot of %d refs: %d git processes in %s; 1-ref control: %d git processes in %s (default endpoint timeout %s)",
		large.observed, large.processes, large.elapsed, control.processes, control.elapsed, DefaultExternalEffectEndpointTimeout)
	if large.checkRefFormat != 0 {
		t.Errorf("advertisement validation started %d check-ref-format processes", large.checkRefFormat)
	}
	if large.processes != control.processes {
		t.Errorf("snapshot started %d git processes for %d refs but %d for one ref; the count must not grow with the advertisement", large.processes, refCount, control.processes)
	}
	if large.err != nil {
		t.Fatalf("baseline of a %d-ref destination failed after %s: %v", refCount, large.elapsed, large.err)
	}
	if control.err != nil {
		t.Fatalf("baseline of a 1-ref destination failed: %v", control.err)
	}
	if large.observed < refCount {
		t.Fatalf("observed %d refs, want at least %d", large.observed, refCount)
	}
}

type effectSnapshotProcessCount struct {
	processes, checkRefFormat, observed int
	elapsed                             time.Duration
	err                                 error
}

// effectSnapshotProcesses snapshots a fresh source whose only destination is a
// local bare repository advertising refCount extra refs, and counts every git
// process the snapshot starts.
func effectSnapshotProcesses(t *testing.T, refCount int) effectSnapshotProcessCount {
	t.Helper()
	source := baselineSource(t)
	destination := filepath.Join(t.TempDir(), "destination.git")
	baselineGit(t, "", "clone", "-q", "--bare", source, destination)
	head := baselineGit(t, source, "rev-parse", "HEAD")
	var updates strings.Builder
	for i := range refCount {
		fmt.Fprintf(&updates, "create refs/pull/%d/head %s\n", i, head)
	}
	cmd := exec.Command("git", "update-ref", "--stdin")
	cmd.Env = localOnlyGitEnv(os.Environ())
	cmd.Dir, cmd.Stdin = destination, strings.NewReader(updates.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seed refs: %v\n%s", err, out)
	}
	baselineGit(t, source, "remote", "add", "origin", destination)

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "argv.log")
	wrapper := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> '" + log + "'\nexec '" + realGit + "' \"$@\"\n"
	baselineWrite(t, filepath.Join(bin, "git"), []byte(wrapper), 0700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx := t.Context()
	start := time.Now()
	snapshot, snapshotErr := newEffectSnapshot(ctx, source, effectOptions(ctx))
	result := effectSnapshotProcessCount{elapsed: time.Since(start), err: snapshotErr}
	if snapshot != nil {
		result.observed = len(snapshot.refs[destination])
		snapshot.close()
	}
	logs, err := os.OpenRoot(filepath.Dir(log))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logs.Close() }() // Root close is cleanup; the receipt read is checked below.
	data, err := logs.ReadFile(filepath.Base(log))
	if err != nil {
		t.Fatal(err)
	}
	result.processes = strings.Count(string(data), "\n")
	result.checkRefFormat = strings.Count(string(data), "check-ref-format\n")
	return result
}

func TestEffectSnapshotFailureReportsRedactedCause(t *testing.T) {
	const (
		rawURL  = "https://login@host.invalid/repo"
		locator = `remote "origin" (fetch URL #1)`
		reason  = "remote_baseline_unreadable"
		oid     = "1111111111111111111111111111111111111111"
	)
	classes := make(map[string]string)
	for _, tc := range []struct {
		name, command, class, guidance string
	}{
		{"timeout", "exec sleep 5", "deadline", "Check the remote's response time and advertisement size."},
		{"malformed", "printf 'malformed row\\n'", "invalid_advertisement", "malformed, ambiguous or invalid reference names"},
		{"ambiguous", "printf '" + oid + "\\trefs/heads/main\\nabababababababababababababababababababab\\trefs/heads/main\\n'", "invalid_advertisement", "malformed, ambiguous or invalid reference names"},
		{"invalid", "printf '" + oid + "\\trefs/heads/a..b\\n'", "invalid_advertisement", "malformed, ambiguous or invalid reference names"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ws := resultFixture(t)
			baselineGit(t, ws.RootDir, "remote", "add", "origin", rawURL)
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("EFFECT_TEST_GIT", realGit)
			git := diagnosticGitScript(t, `case "$1:$2:$3" in
  ls-remote:--get-url:--) exit 1 ;;
  -c:*:ls-remote) printf '%s\n' "$6" >&2; `+tc.command+`; exit 0 ;;
esac
exec "$EFFECT_TEST_GIT" "$@"
`)
			t.Setenv("PATH", filepath.Dir(git)+string(os.PathListSeparator)+os.Getenv("PATH"))
			ctx := WithExternalEffectCheckOptions(t.Context(), ExternalEffectCheckOptions{EndpointTimeout: 500 * time.Millisecond})
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
				t.Fatal("unavailable baseline entered engine")
				return gate.StageOutput{}, nil
			}}
			lease := effectLease(ws)
			started := time.Now()
			_, err = executeObservedFixture(ctx, ctx, engine, lease, ws, ExternalEffectInvocation{Required: true})
			var unavailable *ExternalEffectCheckError
			if !errors.As(err, &unavailable) {
				t.Fatalf("expected unavailable baseline: %v", err)
			}
			if got := unavailable.Evidence.Reason; got != reason {
				t.Errorf("reason = %q, want %q", got, reason)
			}
			class := string(unavailable.Evidence.ErrorClass)
			classes[tc.name] = class
			if class != tc.class {
				t.Errorf("evidence error class = %q, want %q", class, tc.class)
			}
			var event EscalationEvent
			source := &MockTaskSource{EscalateFn: func(_ context.Context, _ string, e EscalationEvent) error {
				event = e
				return nil
			}}
			finalizer := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: lease, Source: source})
			handled, finalErr := FinalizeExternalEffect(ctx, finalizer, lease, ws, unavailable)
			if !handled || source.EscalateCalls != 1 || !errors.Is(finalErr, unavailable) {
				t.Fatalf("expected one escalation preserving the refused baseline, got %d reports and %v", source.EscalateCalls, finalErr)
			}
			if got := event.Metadata["external_effect_error_class"]; got != tc.class {
				t.Errorf("escalation metadata error class = %q, want %q", got, tc.class)
			}
			if tc.name == "timeout" {
				deadline, err := time.Parse(time.RFC3339Nano, event.Metadata["external_effect_deadline"])
				if err != nil || deadline.Before(started.Add(500*time.Millisecond)) || deadline.After(time.Now()) ||
					event.Metadata["external_effect_phase"] != "baseline" || event.Metadata["external_effect_read"] != "ref_advertisement" {
					t.Errorf("endpoint timeout metadata missing effective deadline: %v", event.Metadata)
				}
				if !strings.Contains(event.Question, "phase=baseline read=ref_advertisement deadline=") {
					t.Errorf("endpoint timeout question missing read and deadline: %q", event.Question)
				}
			}
			for _, diagnostic := range []struct{ surface, text string }{
				{"escalation", event.Question},
				{"ad hoc CLI", unavailable.Error()},
			} {
				for _, want := range []string{locator, "error_class=" + tc.class, tc.guidance} {
					if !strings.Contains(diagnostic.text, want) {
						t.Errorf("%s missing %q: %q", diagnostic.surface, want, diagnostic.text)
					}
				}
				if strings.Contains(diagnostic.text, "login@") || strings.Contains(diagnostic.text, rawURL) {
					t.Errorf("%s leaked URL userinfo: %q", diagnostic.surface, diagnostic.text)
				}
			}
		})
	}
	for _, name := range []string{"malformed", "ambiguous", "invalid"} {
		if classes["timeout"] == classes[name] {
			t.Errorf("timeout and %s have the same error class %q", name, classes[name])
		}
	}
}

// The in-process validator may refuse names Git accepts, never the reverse.
func TestEffectRefNameNeverAcceptsWhatGitRefuses(t *testing.T) {
	accepted := []string{"refs/heads/main", "refs/heads/weft/lease/190febd1c1d5b5d998f8f0b4c8f165e2", "refs/pull/12/head", "refs/tags/v1.2.3", "refs/heads/a.b", "refs/heads/feature/@x", "refs/remotes/origin/HEAD"}
	for _, ref := range accepted {
		if !validEffectRefName(ref) {
			t.Errorf("refused ordinary ref %q", ref)
		}
	}
	parts := []string{"a", ".a", "a.", "a.lock", "a..b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", "a\\b", "a b", "a@{b", "@", "", "a\x7fb", "a\tb", "-a", "a.lock.b", "\xff"}
	for _, x := range parts {
		for _, y := range parts {
			for _, ref := range []string{"refs/" + x, "refs/" + x + "/" + y, "refs/heads/" + x + "/" + y + "/", "refs//" + x} {
				if !validEffectRefName(ref) {
					continue
				}
				if err := exec.Command("git", "check-ref-format", ref).Run(); err != nil {
					t.Errorf("accepted %q, which git check-ref-format refuses", ref)
				}
			}
		}
	}
}

func TestEffectRefNameMatchesGitCheckRefFormat(t *testing.T) {
	for _, tc := range []struct {
		name, ref string
		valid     bool
	}{
		{"branch", "refs/heads/main", true},
		{"nested_branch", "refs/heads/weft/lease/run", true},
		{"pull_request", "refs/pull/12/head", true},
		{"tag", "refs/tags/v1.2.3", true},
		{"remote_tracking", "refs/remotes/origin/HEAD", true},
		{"internal_dot", "refs/heads/a.b", true},
		{"intermediate_final_dot", "refs/heads/a.b./b", true},
		{"double_dot", "refs/heads/a..b", false},
		{"dot_dot_component", "refs/heads/../b", false},
		{"leading_dot", "refs/heads/.a/b", false},
		{"trailing_dot", "refs/heads/a.b.", false},
		{"dot_lock_suffix", "refs/heads/a.lock", false},
		{"dot_lock_component", "refs/heads/a.lock/b", false},
		{"dot_lock_infix", "refs/heads/a.lock.b", true},
		{"at_brace", "refs/heads/a@{b", false},
		{"at_brace_suffix", "refs/heads/@{", false},
		{"at_component", "refs/@", true},
		{"at_infix", "refs/heads/a@b", true},
		{"at_suffix", "refs/heads/a@", true},
		{"open_brace", "refs/{", true},
		{"close_brace", "refs/heads/a}b", true},
		{"double_quote", "refs/heads/a\"b", true},
		{"single_quote", "refs/heads/a'b", true},
		{"dash_prefix", "refs/heads/-a", true},
		{"non_utf8", "refs/heads/\xff", true},
		{"tab_control", "refs/heads/a\tb", false},
		{"newline_control", "refs/heads/a\nb", false},
		{"del_control", "refs/heads/a\x7fb", false},
		{"trailing_slash", "refs/heads/a/", false},
		{"empty_component", "refs//a", false},
		{"empty_tail", "refs/", false},
		{"space", "refs/heads/a b", false},
		{"tilde", "refs/heads/a~b", false},
		{"caret", "refs/heads/a^b", false},
		{"colon", "refs/heads/a:b", false},
		{"question_mark", "refs/heads/a?b", false},
		{"asterisk", "refs/heads/a*b", false},
		{"open_bracket", "refs/heads/a[b", false},
		{"backslash", "refs/heads/a\\b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "git", "check-ref-format", tc.ref)
			cmd.Env = localOnlyGitEnv(os.Environ())
			err := cmd.Run()
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatalf("git check-ref-format %q failed to evaluate: %v", tc.ref, err)
				}
			}
			gitValid := err == nil
			if gitValid != tc.valid {
				t.Errorf("git check-ref-format %q = %t, want %t", tc.ref, gitValid, tc.valid)
			}
			if got := validEffectRefName(tc.ref); got != gitValid {
				t.Errorf("validEffectRefName(%q) = %t, git check-ref-format = %t", tc.ref, got, gitValid)
			}
		})
	}
}

// Shared-source allocation creates the lease branch through a transient
// refs/heads/...lock file. That is not object-graph damage.
func TestEffectInventoryToleratesConcurrentRefLock(t *testing.T) {
	source := baselineSource(t)
	snapshot, err := newEffectSnapshot(context.Background(), source, effectOptions(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.close()
	inventory := func() error {
		_, _, _, err := (&effectGraphReader{snapshot: snapshot}).inventory(context.Background(), source)
		return err
	}
	if err := inventory(); err != nil {
		t.Fatalf("quiescent control: %v", err)
	}
	lock := filepath.Join(source, ".git", "refs", "heads", "weft", "lease", "190febd1c1d5b5d998f8f0b4c8f165e2.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0700); err != nil {
		t.Fatal(err)
	}
	baselineWrite(t, lock, nil, 0600)
	if err := inventory(); err != nil {
		t.Fatalf("inventory beside an in-flight branch creation: %v", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}

	// Fail-closed controls: graph damage and a dangling ref still refuse.
	bad := filepath.Join(source, ".git", "refs", "heads", "dangling")
	baselineWrite(t, bad, []byte("1111111111111111111111111111111111111111\n"), 0600)
	if err := inventory(); err == nil {
		t.Fatal("inventory accepted a ref to a missing object")
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	blob := baselineGit(t, source, "rev-parse", "HEAD:answer.txt")
	object := filepath.Join(source, ".git", "objects", blob[:2], blob[2:])
	objects, err := os.OpenRoot(filepath.Dir(object))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = objects.Close() }() // Root close is cleanup; the fixture rename is checked below.
	if err := objects.Rename(filepath.Base(object), filepath.Base(object)+".gone"); err != nil {
		t.Fatal(err)
	}
	if err := inventory(); err == nil {
		t.Fatal("inventory accepted a missing object")
	}
}

func TestEffectCredentialedAdvertisementKeepsAttribution(t *testing.T) {
	git := diagnosticGitScript(t, "if [ \"$1\" = config ]; then exit 0; fi\nprintf '%s\\n' \"$EFFECT_REMOTE_ENV\" >&2\nexit 23\n")
	seen := false
	ctx := WithDiagnosticSanitizer(t.Context(), func(string) string {
		seen = true
		return "<redacted>"
	})
	snapshot := &effectSnapshot{git: git, reader: t.TempDir(), destinations: []string{"https://example.invalid/repo"}, env: []string{"EFFECT_REMOTE_ENV=wrong"}, remoteEnv: []string{"EFFECT_REMOTE_ENV=https://login:secret@proxy.invalid"}}
	_, err := snapshot.postcheck(ctx, "", effectOptions(ctx))
	var facts *GitObservationError
	if !errors.As(err, &facts) || facts.Subcommand != "ls-remote" || facts.ArgvClass != "ref_advertisement" || facts.ExitCode == nil || *facts.ExitCode != 23 || seen || facts.Stderr != "<stderr withheld: credential_transport>" {
		t.Fatalf("advertisement lost remote policy/attribution: %v %#v", err, facts)
	}
}

func TestEffectCredentialAndHTTPConfigurationFingerprinted(t *testing.T) {
	source := baselineSource(t)
	before, _, err := effectDestinations(t.Context(), "git", source)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"credential.helper", "http.proxy"} {
		baselineGit(t, source, "config", key, "fixture-value")
		after, _, err := effectDestinations(t.Context(), "git", source)
		if err != nil || before == after {
			t.Fatalf("configuration fingerprint ignored %s: %v", key, err)
		}
		before = after
	}
}

func TestEffectInventoryRejectsGarbageRef(t *testing.T) {
	source := baselineSource(t)
	snapshot, err := newEffectSnapshot(t.Context(), source, effectOptions(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.close()
	files, err := os.OpenRoot(filepath.Join(source, ".git", "refs", "heads"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Root close is cleanup; the fixture write is checked below.
	if err := files.WriteFile("garbage", []byte("garbage\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := (&effectGraphReader{snapshot: snapshot}).inventory(t.Context(), source); err == nil {
		t.Fatal("inventory accepted a garbage ref")
	}
}

// The switch is requested only from a Git that documents it, and deciding so
// starts no process beyond the reader's existing version probe.
func TestEffectIntegrityRequestsNoReferencesOnlyWhereSupported(t *testing.T) {
	for version, want := range map[string]bool{"2.36.0": false, "2.49.9": false, "2.50.0": true} {
		t.Run(version, func(t *testing.T) {
			g := gitfake.New(t, gitfake.Version(version), "exit 0")
			reader := &effectGraphReader{snapshot: &effectSnapshot{git: g.Path, env: os.Environ()}}
			if err := reader.integrity(t.Context(), t.TempDir()); err != nil {
				t.Fatal(err)
			}
			args := g.Args(t)
			if len(args) != 2 || args[0] != "--version" || !strings.Contains(args[1], " fsck ") {
				t.Fatalf("invocations %q", args)
			}
			if got := strings.Contains(args[1], "--no-references"); got != want {
				t.Fatalf("fsck argv %q: --no-references = %v, want %v", args[1], got, want)
			}
		})
	}
}

func TestEffectIntegrityPreservesCompatibilityProbeAttribution(t *testing.T) {
	g := gitfake.New(t, "printf 'probe-causal-marker\\n' >&2; exit 23", "exit 0")
	ctx := WithDiagnosticSanitizers(t.Context(), DiagnosticSanitizers{Publication: func(s string) string { return s }, SharedProbe: func(s string) string { return s }})
	reader := &effectGraphReader{snapshot: &effectSnapshot{git: g.Path}}
	for range 2 {
		err := reader.integrity(ctx, t.TempDir())
		var facts *GitObservationError
		if !errors.As(err, &facts) || facts.Subcommand != "--version" || facts.ArgvClass != "compatibility_probe" || facts.Status != "exited" || facts.ExitCode == nil || *facts.ExitCode != 23 || !facts.StderrComplete || facts.Stderr != "probe-causal-marker\n" {
			t.Fatalf("integrity lost compatibility attribution: %v %#v", err, facts)
		}
	}
	if got := g.Args(t); len(got) != 1 || got[0] != "--version" {
		t.Fatalf("extra probe: %v", got)
	}
}
