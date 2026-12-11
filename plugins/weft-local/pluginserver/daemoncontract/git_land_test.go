package daemoncontract_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

const landTargetRef = "refs/heads/main"

type gitLandFixture struct {
	t                                     *testing.T
	root, remote, competing, status, refs string
	scope                                 daemonproto.GitLandScope
	source                                daemonproto.GitLandSource
	server                                *pluginserver.Server
}

func TestGitLandConformance(t *testing.T) {
	f := newGitLandFixture(t, false)
	manifestBytes, err := os.ReadFile("../../plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(manifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	component := manifest.Components.Get(daemonproto.ComponentGitHost)
	if component == nil || !component.Enabled || !slices.ContainsFunc(component.Capabilities, func(c plugin.CapabilityDecl) bool {
		return c.Name == daemonproto.CapabilityGitLandV1 && c.Trust == "local"
	}) {
		t.Fatal("plugin manifest does not declare the served capability")
	}
	receipt := conformancetest.RunGitLand(t, f.scope, f.source, f.invoke)
	f.assertLanded(receipt)
	f.assertCheckout()
}

func TestGitLandTargetMoved(t *testing.T) {
	f := newGitLandFixture(t, false)
	prepared := f.prepare()
	// This writer is independent of the source worktree and plugin.
	f.git(f.remote, "update-ref", landTargetRef, f.competing, prepared.ExpectedTargetOID)
	request := f.applyRequest(prepared)
	reply := f.request(daemonproto.MethodGitLandApply, request)
	if got := f.git(f.remote, "rev-parse", landTargetRef); got != f.competing {
		t.Fatalf("target overwritten: got %s, want intervening writer %s", got, f.competing)
	}
	if reason, ok := daemonproto.GitLandErrorReason(reply.Error); !ok || reason != daemonproto.GitLandTargetMoved {
		t.Fatalf("apply reason = %q, want %q (reply: %+v)", reason, daemonproto.GitLandTargetMoved, reply.Error)
	}
	f.release(prepared.OperationID)
	f.assertCheckout()
}

func TestGitLandRebaseConflict(t *testing.T) {
	f := newGitLandFixture(t, true)
	f.refusal(daemonproto.MethodGitLandPrepare, f.prepareRequest(), daemonproto.GitLandRebaseConflict)
	if got := f.git(f.remote, "rev-parse", landTargetRef); got == f.source.BaseOID {
		t.Fatal("fixture did not exercise a rebase onto a changed base")
	}
	if got := f.git(f.remote, "rev-parse", landTargetRef); got != f.targetBefore() {
		t.Fatalf("conflict changed target to %s", got)
	}
	f.assertCheckout()
}

func TestGitLandLocalBareTarget(t *testing.T) {
	f := newGitLandFixture(t, false)
	f.scope.Repository = f.remote
	receipt := conformancetest.RunGitLand(t, f.scope, f.source, f.invoke)
	f.assertLanded(receipt)
	f.assertCheckout()
}

func TestGitLandRejectsChangedCandidate(t *testing.T) {
	f := newGitLandFixture(t, false)
	p := f.prepare()
	request := f.applyRequest(p)
	request.VerifiedTreeOID = f.git(f.root, "rev-parse", p.ExpectedTargetOID+"^{tree}")
	f.refusal(daemonproto.MethodGitLandApply, request, daemonproto.GitLandCandidateChanged)
	if got := f.git(f.remote, "rev-parse", landTargetRef); got != p.ExpectedTargetOID {
		t.Fatalf("changed evidence updated target: %s", got)
	}
	f.release(p.OperationID)
	f.assertCheckout()
}

func newGitLandRepository(t *testing.T) *gitLandFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &gitLandFixture{t: t, root: filepath.Join(dir, "source"), remote: filepath.Join(dir, "target")}
	f.git(dir, "init", "-q", "-b", "operator", f.root)
	f.git(dir, "init", "-q", "--bare", f.remote)
	f.git(f.root, "config", "user.name", "Fixture")
	f.git(f.root, "config", "user.email", "fixture@example.invalid")
	f.git(f.root, "config", "commit.gpgSign", "false")
	return f
}

func newGitLandFixture(t *testing.T, conflict bool) *gitLandFixture {
	t.Helper()
	f := newGitLandRepository(t)
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		f.git(f.root, "add", "--", name)
		f.git(f.root, "commit", "-qm", data)
	}
	write("shared", "starting point")
	base := f.git(f.root, "rev-parse", "HEAD")
	f.git(f.root, "checkout", "-qb", "result")
	write("shared", "source change")
	head := f.git(f.root, "rev-parse", "HEAD")
	f.git(f.root, "checkout", "-qb", "target", base)
	if conflict {
		write("shared", "conflicting target change")
	} else {
		write("separate", "independent target change")
	}
	f.git(f.root, "remote", "add", "origin", f.remote)
	f.git(f.root, "push", "-q", "origin", "HEAD:"+landTargetRef)
	write("other", "intervening writer")
	f.competing = f.git(f.root, "rev-parse", "HEAD")
	f.git(f.root, "push", "-q", "origin", "HEAD:refs/heads/competing")
	f.git(f.root, "checkout", "-q", "operator")
	if err := os.WriteFile(filepath.Join(f.root, "shared"), []byte("operator edit"), 0600); err != nil {
		t.Fatal(err)
	}
	f.scope = daemonproto.GitLandScope{Project: f.root, Repository: "origin", TargetRef: landTargetRef}
	f.source = daemonproto.GitLandSource{Repository: f.root, Ref: "refs/heads/result", BaseOID: base, HeadOID: head}
	f.status = f.git(f.root, "status", "--porcelain=v1")
	f.refs = f.git(f.root, "for-each-ref", "--format=%(refname) %(objectname)")
	f.server = f.newServer()
	return f
}

func (f *gitLandFixture) newServer() *pluginserver.Server {
	f.t.Helper()
	p, err := weftlocal.New(filepath.Join(f.root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(runtimepath.Capture()))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = p.Close() })
	reg := pluginserver.NewRegistry()
	components, err := pluginserver.RegisterStdioHandlers(reg, p, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	if !slices.Contains(components, daemonproto.ComponentGitHost) {
		f.t.Fatal("production registration omits git host")
	}
	return pluginserver.NewServer("weft-local", "fixture", components, reg)
}

func (f *gitLandFixture) invoke(method string, raw json.RawMessage) transport.Response {
	f.t.Helper()
	return servertest.StdioRoundtrip(f.t, f.server, daemonproto.ComponentGitHost, method, raw)
}

func (f *gitLandFixture) request(method string, request any) transport.Response {
	f.t.Helper()
	raw, err := json.Marshal(request)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.invoke(method, raw)
}

func (f *gitLandFixture) refusal(method string, request any, want daemonproto.GitLandReason) {
	f.t.Helper()
	got := f.request(method, request)
	reason, ok := daemonproto.GitLandErrorReason(got.Error)
	if !ok || reason != want {
		f.t.Fatalf("%s reason = %q, want %q (reply: %+v)", method, reason, want, got.Error)
	}
}

func (f *gitLandFixture) targetBefore() string {
	return f.git(f.remote, "rev-parse", "refs/heads/competing^")
}

func (f *gitLandFixture) prepareRequest() daemonproto.GitLandPrepareRequest {
	return daemonproto.GitLandPrepareRequest{
		Scope: f.scope, OperationID: "fixture-operation", Source: f.source, ExpectedTargetOID: f.targetBefore(),
	}
}

func (f *gitLandFixture) prepare() daemonproto.GitLandPrepareResponse {
	f.t.Helper()
	request := f.prepareRequest()
	reply := f.request(daemonproto.MethodGitLandPrepare, request)
	servertest.AssertNoProtocolError(f.t, reply)
	prepared, err := daemonproto.DecodeGitLandPrepareResponse(reply.Result, request)
	if err != nil {
		f.t.Fatal(err)
	}
	if prepared.VerificationRoot == f.root || !strings.Contains(f.git(f.root, "worktree", "list", "--porcelain"), prepared.VerificationRoot) {
		f.t.Fatalf("did not use a separate linked worktree: %+v", prepared)
	}
	if got := f.git(prepared.VerificationRoot, "rev-parse", "HEAD^"); got != request.ExpectedTargetOID {
		f.t.Fatalf("prepared on wrong base: %s", got)
	}
	return prepared
}

func (f *gitLandFixture) applyRequest(prepared daemonproto.GitLandPrepareResponse) daemonproto.GitLandApplyRequest {
	return daemonproto.GitLandApplyRequest{
		GitLandPrepareRequest: f.prepareRequest(), CandidateOID: prepared.CandidateOID,
		VerifiedTreeOID: prepared.CandidateTreeOID, WorkspaceHandle: prepared.WorkspaceHandle,
	}
}

func (f *gitLandFixture) release(operation string) {
	f.t.Helper()
	// A new provider process can look up the allocation even without the handle.
	f.server = f.newServer()
	request := daemonproto.GitLandReleaseRequest{Scope: f.scope, OperationID: operation}
	reply := f.request(daemonproto.MethodGitLandRelease, request)
	servertest.AssertNoProtocolError(f.t, reply)
	if result, err := daemonproto.DecodeGitLandReleaseResponse(reply.Result, request); err != nil || result.Disposition != "removed" {
		f.t.Fatalf("release = %+v, err = %v", result, err)
	}
}

func (f *gitLandFixture) assertCheckout() {
	f.t.Helper()
	if head, status := f.git(f.root, "rev-parse", "HEAD"), f.git(f.root, "status", "--porcelain=v1"); head != f.source.BaseOID || status != f.status {
		f.t.Fatalf("operator checkout changed: HEAD=%s status=%q", head, status)
	}
	if refs := f.git(f.root, "for-each-ref", "--format=%(refname) %(objectname)"); refs != f.refs {
		f.t.Fatalf("source refs changed:\n%s\nwant:\n%s", refs, f.refs)
	}
	if data, err := os.ReadFile(filepath.Join(f.root, "shared")); err != nil || string(data) != "operator edit" {
		f.t.Fatalf("operator file changed: %q, %v", data, err)
	}
	if worktrees := f.git(f.root, "worktree", "list", "--porcelain"); strings.Count(worktrees, "worktree ") != 1 {
		f.t.Fatalf("landing worktree leaked:\n%s", worktrees)
	}
}

func (f *gitLandFixture) assertLanded(receipt daemonproto.GitLandApplyResponse) {
	f.t.Helper()
	if head := f.git(f.remote, "rev-parse", landTargetRef); head != receipt.AppliedCommitOID {
		f.t.Fatalf("bare target = %s, want %s", head, receipt.AppliedCommitOID)
	}
	if parent := f.git(f.remote, "rev-parse", landTargetRef+"^"); parent != f.targetBefore() {
		f.t.Fatalf("landed commit was not rebased onto the previous target: %s", parent)
	}
}

func (f *gitLandFixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), "git", args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}
