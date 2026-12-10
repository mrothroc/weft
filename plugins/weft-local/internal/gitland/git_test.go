package gitland

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

const landTargetRef = "refs/heads/main"

// isolateGit points the test at a throwaway HOME and disables the system and
// operator configuration, so no test run can read or write the account's git
// config.
func isolateGit(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func sourceRefs(t *testing.T, project string) string {
	t.Helper()
	return mustGit(t, project, "for-each-ref", "--format=%(refname) %(objectname)")
}

// pushFixture builds a source checkout with a configured origin remote and one
// command-line-remote allocation. It returns the prepared allocation, the target
// endpoint, the request that lands candidate onto the target, and the target ref.
type pushFixture struct {
	project, targetPath, targetRef, expected, candidate string
	allocation                                          allocation
	target                                              endpoint
	request                                             wire.GitLandApplyRequest
}

func newPushFixture(t *testing.T) pushFixture {
	t.Helper()
	isolateGit(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(dir, "source")
	targetPath := filepath.Join(dir, "target")
	mustGit(t, dir, "init", "-q", "-b", "main", project)
	mustGit(t, dir, "init", "-q", "--bare", targetPath)
	mustGit(t, project, "config", "user.name", "Fixture")
	mustGit(t, project, "config", "user.email", "fixture@example.invalid")
	mustGit(t, project, "config", "commit.gpgSign", "false")

	if err := os.WriteFile(filepath.Join(project, "file"), []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	mustGit(t, project, "add", "--", "file")
	mustGit(t, project, "commit", "-qm", "one")
	expected := mustGit(t, project, "rev-parse", "HEAD")

	mustGit(t, project, "remote", "add", "origin", targetPath)
	// A configured-remote push creates the remote-tracking ref that must not
	// move when the land later pushes to the same endpoint by URL.
	mustGit(t, project, "push", "-q", "origin", "HEAD:"+landTargetRef)
	if got := mustGit(t, project, "rev-parse", "refs/remotes/origin/main"); got != expected {
		t.Fatalf("fixture tracking ref = %s, want %s", got, expected)
	}

	if err := os.WriteFile(filepath.Join(project, "file"), []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	mustGit(t, project, "add", "--", "file")
	mustGit(t, project, "commit", "-qm", "two")
	candidate := mustGit(t, project, "rev-parse", "HEAD")

	target, err := resolveEndpoint(context.Background(), project, "origin", true)
	if err != nil {
		t.Fatalf("resolveEndpoint(origin): %v", err)
	}
	if target.local {
		t.Fatal("fixture origin resolved to a local endpoint")
	}
	handle := digest(project, "gitland-push-regression")
	a := allocation{operation: operation{project: project}, handle: handle}
	request := wire.GitLandApplyRequest{
		GitLandPrepareRequest: wire.GitLandPrepareRequest{
			Scope:             wire.GitLandScope{Project: project, Repository: "origin", TargetRef: landTargetRef},
			ExpectedTargetOID: expected,
		},
		CandidateOID: candidate,
	}
	return pushFixture{
		project: project, targetPath: targetPath, targetRef: landTargetRef,
		expected: expected, candidate: candidate, allocation: a, target: target, request: request,
	}
}

func (f pushFixture) remoteName() string { return "weft-land-" + f.allocation.handle }

// TestUpdateTargetKeepsSourceRefs proves the real push path leaves every ref in
// the operator checkout untouched, including the remote-tracking ref that git
// 2.56 starts moving for an unconfigured URL push destination.
func TestUpdateTargetKeepsSourceRefs(t *testing.T) {
	f := newPushFixture(t)
	before := sourceRefs(t, f.project)
	if !strings.Contains(before, "refs/remotes/origin/main "+f.expected) {
		t.Fatalf("fixture lacks the tracking ref under test:\n%s", before)
	}
	if err := f.allocation.updateTarget(context.Background(), f.request, f.target, endpoint{}); err != nil {
		t.Fatalf("updateTarget: %v", err)
	}
	if got := mustGit(t, f.targetPath, "rev-parse", f.targetRef); got != f.candidate {
		t.Fatalf("target ref = %s, want candidate %s", got, f.candidate)
	}
	if after := sourceRefs(t, f.project); after != before {
		t.Fatalf("source refs changed after land:\n%s\nwant:\n%s", after, before)
	}
	if got := mustGit(t, f.project, "rev-parse", "refs/remotes/origin/main"); got != f.expected {
		t.Fatalf("tracking ref moved to %s, want %s", got, f.expected)
	}
}

// TestUpdateTargetRefusesConfiguredRemoteName proves a pre-existing config under
// the command-line remote name refuses the push before the target is touched.
func TestUpdateTargetRefusesConfiguredRemoteName(t *testing.T) {
	f := newPushFixture(t)
	mustGit(t, f.project, "config", "remote."+f.remoteName()+".fetch",
		"+refs/heads/*:refs/remotes/"+f.remoteName()+"/*")
	err := f.allocation.updateTarget(context.Background(), f.request, f.target, endpoint{})
	if err == nil {
		t.Fatal("updateTarget accepted a pre-existing remote.<name> config")
	}
	var protocolErr *transport.ProtocolError
	if !errors.As(err, &protocolErr) {
		t.Fatalf("updateTarget error type = %T, want *transport.ProtocolError", err)
	}
	if reason, ok := wire.GitLandErrorReason(protocolErr); !ok || reason != wire.GitLandFailed {
		t.Fatalf("refusal reason = %q, %v, want %q", reason, ok, wire.GitLandFailed)
	}
	if got := mustGit(t, f.targetPath, "rev-parse", f.targetRef); got != f.expected {
		t.Fatalf("refused push updated target to %s, want %s", got, f.expected)
	}
}
