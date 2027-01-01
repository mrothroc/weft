//go:build unix

package dispatch_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestAdhocClaimHandoffAdmission(t *testing.T) {
	deps, engine, policy, scopeCalls := scopeRefusalFixture(t, func(int) bool { return false })
	svc := dispatch.NewService(deps)
	for _, h := range []daemonproto.ClaimHandoff{{Actor: "a"}, {Reason: "r"}, {Actor: "a", Reason: "r"}} {
		in := taskInput()
		in.ClaimHandoff = h
		out, err := svc.Dispatch(t.Context(), in)
		want := "CLAIM_HANDOFF_INVALID"
		if h.Valid() {
			want = "CLAIM_HANDOFF_UNSUPPORTED"
		}
		diagnostic := dispatch.DiagnoseAdhoc(out, err)
		if diagnostic == nil || diagnostic.ErrorKind != want || out.RunID != "" || len(engine.Roots()) != 0 || *scopeCalls != 0 || len(policy.Calls) != 0 {
			t.Fatalf("unsupported or incomplete handoff had effects: %+v %v", out, err)
		}
		if _, e := os.Stat(filepath.Join(policy.Root, ".weft", "daemon.db")); !errors.Is(e, os.ErrNotExist) {
			t.Fatalf("unexpected journal: %v", e)
		}
	}
	deps.Adhoc.EngineFactory = func(string) (executor.RuntimeEngine, error) { return adhoctest.FailedEngine{}, nil }
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), taskInput())
	if err == nil || out.Observation == nil || out.Observation.Terminal.Kind != executor.TerminalReportFail || out.Authorship != nil || out.AuthorshipStatus != "unavailable" {
		t.Fatalf("legacy dispatch: %+v %v", out.ClaimReport, err)
	}
}

// Stop before issuing a reserve. A handoff belongs to this admission even
// when issuance fails, and never becomes an inherited execution setting.
func TestAdhocClaimHandoffSingleUse(t *testing.T) {
	deps, _, policy, calls := scopeRefusalFixture(t, func(int) bool { return true })
	deps.Adhoc.ClaimReporting = true
	svc := dispatch.NewService(deps)
	in := taskInput()
	in.AdmissionKey = "handoff"
	in.ClaimHandoff = daemonproto.ClaimHandoff{Actor: "authoriser", Reason: "session ended"}
	ctx := t.Context()
	out, err := svc.Dispatch(ctx, in)
	if err == nil || out.RunID == "" || *calls != 1 {
		t.Fatalf("scope refusal: %+v %v", out, err)
	}
	record, err := admissionstore.New(filepath.Join(policy.Root, ".weft", "daemon.db")).ParkedAdmission(ctx, out.RunID, true)
	if err != nil || bytes.Contains(record.FrozenRequest, []byte("authoriser")) || bytes.Contains(record.FrozenRequest, []byte("session ended")) {
		t.Fatalf("reusable settings must exclude waiver: %v", err)
	}
	if replay, e := svc.Dispatch(ctx, in); !errors.Is(e, dispatch.ErrDispatchReplay) || replay.RunID != out.RunID {
		t.Fatalf("wrong replay: %v", e)
	}
	for _, h := range []daemonproto.ClaimHandoff{{Actor: "other", Reason: "session ended"}, {Actor: "authoriser", Reason: "other"}, {}} {
		in.ClaimHandoff = h
		if _, e := svc.Dispatch(ctx, in); !errors.Is(e, admissionstore.ErrConflict) {
			t.Fatalf("changed waiver did not conflict: %v", e)
		}
	}
	if *calls != 1 {
		t.Fatal("replay tried to reserve again")
	}
}
