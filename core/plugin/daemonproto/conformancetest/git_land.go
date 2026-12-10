package conformancetest

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// RunGitLand exercises the wire contract through a provider's registered
// methods. The fixture supplies a reachable source with a nonempty change.
func RunGitLand(t *testing.T, scope daemonproto.GitLandScope, source daemonproto.GitLandSource, invoke func(string, json.RawMessage) transport.Response) daemonproto.GitLandApplyResponse {
	t.Helper()
	call := func(method string, request any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		reply := invoke(method, raw)
		if reply.Error != nil {
			t.Fatalf("%s: %v", method, reply.Error)
		}
		return reply.Result
	}
	if reply := invoke(daemonproto.MethodGitLandReadTarget, json.RawMessage(`{"scope":{},"unknown":true}`)); reply.Error == nil || reply.Error.Code != transport.ProtocolCodeInvalid {
		t.Fatalf("malformed target read resolved: %+v", reply)
	}

	read := daemonproto.GitLandReadTargetRequest{Scope: scope}
	before, err := daemonproto.DecodeGitLandReadTargetResponse(call(daemonproto.MethodGitLandReadTarget, read), read)
	if err != nil {
		t.Fatal(err)
	}
	prep := daemonproto.GitLandPrepareRequest{
		Scope: scope, OperationID: "conformance", Source: source, ExpectedTargetOID: before.CommitOID,
	}
	candidate, err := daemonproto.DecodeGitLandPrepareResponse(call(daemonproto.MethodGitLandPrepare, prep), prep)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.CandidateTreeOID == before.TreeOID {
		t.Fatal("prepare returned an unchanged tree")
	}
	apply := daemonproto.GitLandApplyRequest{
		GitLandPrepareRequest: prep, CandidateOID: candidate.CandidateOID,
		VerifiedTreeOID: candidate.CandidateTreeOID, WorkspaceHandle: candidate.WorkspaceHandle,
	}
	result, err := daemonproto.DecodeGitLandApplyResponse(call(daemonproto.MethodGitLandApply, apply), apply)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := daemonproto.DecodeGitLandApplyResponse(call(daemonproto.MethodGitLandApply, apply), apply)
	if err != nil || replayed != result {
		t.Fatalf("apply replay = %+v, want %+v: %v", replayed, result, err)
	}
	read.OperationID = prep.OperationID
	after, err := daemonproto.DecodeGitLandReadTargetResponse(call(daemonproto.MethodGitLandReadTarget, read), read)
	if err != nil || after.CommitOID != result.AppliedCommitOID || after.TreeOID != candidate.CandidateTreeOID ||
		after.OperationReceipt == nil || *after.OperationReceipt != result {
		t.Fatalf("readback = %+v, apply = %+v, err = %v", after, result, err)
	}
	release := daemonproto.GitLandReleaseRequest{Scope: scope, OperationID: prep.OperationID, WorkspaceHandle: candidate.WorkspaceHandle}
	for _, want := range []string{"removed", "already_removed"} {
		got, err := daemonproto.DecodeGitLandReleaseResponse(call(daemonproto.MethodGitLandRelease, release), release)
		if err != nil || got.Disposition != want {
			t.Fatalf("release = %+v, want %s: %v", got, want, err)
		}
	}
	return result
}
