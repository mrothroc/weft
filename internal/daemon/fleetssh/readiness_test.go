package fleetssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

const (
	fixtureScope     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	changedScope     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fixtureBoot      = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	changedBoot      = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	wantReadOnlyCode = "FLEET_READINESS_ONLY"
)

func readinessEnrollment() Enrollment {
	e := fixtureEnrollment()
	e.NativeOrigin = fixtureScope
	return e
}

type readinessSpy struct {
	registers, requests, acquires, disconnects int
	activeKey, existingHold                    string
}

func (a *readinessSpy) Register(context.Context, Enrollment, Registration) (string, error) {
	a.registers++
	return "persistent-pool-instance", nil
}

func (a *readinessSpy) Request(_ context.Context, _ SessionBinding, req transport.Request) (json.RawMessage, error) {
	a.requests++
	if req.Method == public.MethodWorkerLease {
		a.acquires++
	}
	a.existingHold = ""
	return json.RawMessage(`{"lease_token":"unexpected-grant"}`), nil
}

func (a *readinessSpy) Disconnect(SessionBinding) {
	a.disconnects++
}

func (a *readinessSpy) assertUnused(t *testing.T) {
	t.Helper()
	if a.registers+a.requests+a.disconnects != 0 || a.acquires != 0 {
		t.Errorf("readiness reached pool authority: register=%d request=%d acquire=%d disconnect=%d",
			a.registers, a.requests, a.acquires, a.disconnects)
	}
}

func TestReadinessAuthorityDeniesLeaseAndEffects(t *testing.T) {
	for _, method := range []string{
		public.MethodWorkerLease, public.MethodWorkerRenew, public.MethodWorkerDecline,
		daemonproto.MethodWorkerAck, daemonproto.MethodWorkerProgress, daemonproto.MethodWorkerOutput,
		public.MethodWorkerComplete, public.MethodWorkerFail, public.MethodWorkerEscalate,
		public.MethodWorkerHoldWorkspaceRecovery, daemonproto.MethodWorkerArtifact,
	} {
		t.Run(method, func(t *testing.T) {
			inner := &readinessSpy{existingHold: "hold-on-original-scope"}
			var authority Authority = &readinessAuthority{inner: inner}
			got, err := authority.Request(t.Context(), SessionBinding{Instance: "preflight"},
				transport.Request{Method: method})
			inner.assertUnused(t)
			if len(got) != 0 || inner.existingHold != "hold-on-original-scope" {
				t.Fatal("readiness returned a result or changed the existing hold")
			}
			requireCode(t, err, wantReadOnlyCode)
		})
	}
}

func TestReadinessProofRefusesLeaseOnWire(t *testing.T) {
	e := readinessEnrollment()
	inner := &readinessSpy{}
	lease := readinessLeaseRequest(t)
	result, wire, err := runReadinessFrames(t, e, inner, validInit(e), registrationRequest(t, fixtureRegistration(e)), lease)
	inner.assertUnused(t)
	if err != nil || result != (ReadinessResult{ScopeID: fixtureScope, Build: e.Build}) {
		t.Errorf("matching registration did not prove readiness: %+v, %v", result, err)
	}
	frames := readFixtureFrames(t, wire)
	if len(frames) != 3 {
		t.Fatalf("want init response, registration proof and lease refusal, got %d frames", len(frames))
	}
	var reply transport.Response
	if !decodeFrame(frames[2], &reply) || reply.Type != transport.TypeResponse || reply.RequestID != lease.RequestID ||
		reply.Error == nil || len(reply.Result) != 0 {
		t.Fatal("lease request did not receive a correlated refusal without a grant")
	}
	requireCode(t, reply.Error, wantReadOnlyCode)
}

func TestReadinessRejectsUnenrolledAndWrongBinding(t *testing.T) {
	for _, name := range []string{"unenrolled", "wrong_binding", "wrong_binding_with_changed_scope", "invalid_scope", "wrong_profile", "wrong_build", "wrong_contract"} {
		t.Run(name, func(t *testing.T) {
			e := readinessEnrollment()
			r, init := fixtureRegistration(e), validInit(e)
			want := "FLEET_ENROLLMENT_MISMATCH"
			switch name {
			case "unenrolled":
				r.EnrollmentID = "unenrolled"
			case "wrong_binding":
				r.Worker.Identity.WorkerID = "another-worker"
			case "wrong_binding_with_changed_scope":
				r.Worker.Identity.WorkerID = "another-worker"
				r.NativeOrigin = changedScope
			case "invalid_scope":
				r.NativeOrigin = "not-a-native-scope"
			case "wrong_profile":
				r.Profile = "other-profile"
			case "wrong_build":
				r.Build = "other-build"
				want = "FLEET_BUILD_MISMATCH"
			case "wrong_contract":
				init.ProtocolVersion = "0.0"
				want = "FLEET_CONTRACT_MISMATCH"
			}
			req := registrationRequest(t, r)
			inner := &readinessSpy{}
			result, wire, err := runReadinessFrames(t, e, inner, init, req, readinessLeaseRequest(t))
			inner.assertUnused(t)
			if result != (ReadinessResult{}) {
				t.Errorf("failed attempt returned readiness: %+v", result)
			}
			var changed *ScopeChanged
			if errors.As(err, &changed) {
				t.Error("unmatched worker reported a verified scope change")
			}
			requireCode(t, refusal(t, wire, err, req.RequestID), want)
		})
	}
}

func TestFailedReadinessLeavesActiveAuthorityUntouched(t *testing.T) {
	e := readinessEnrollment()
	inner := &readinessSpy{activeKey: "current-client", existingHold: "hold-on-original-scope"}
	result, wire, err := runReadinessFrames(t, e, inner, validInit(e))
	inner.assertUnused(t)
	if result != (ReadinessResult{}) || inner.activeKey != "current-client" || inner.existingHold != "hold-on-original-scope" {
		t.Fatal("incomplete registration produced a proof or changed the active enrollment")
	}
	if bytes.Contains(wire, []byte("session_instance")) {
		t.Fatal("incomplete registration produced a session instance")
	}
	requireCode(t, err, "FLEET_PREFLIGHT_FAILED")
}

func TestReadinessAcceptsSameScopeAcrossBootChange(t *testing.T) {
	for _, boot := range []string{fixtureBoot, changedBoot} {
		t.Run(boot[:8], func(t *testing.T) {
			e := readinessEnrollment()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			coordinator, remote := fixturePipe(t, ctx)
			type outcome struct {
				result ReadinessResult
				err    error
			}
			done := make(chan outcome, 1)
			inner := &readinessSpy{}
			go func() {
				result, err := serveReadiness(ctx, coordinator, coordinator, e, inner)
				_ = coordinator.Close()
				done <- outcome{result, err}
			}()
			reg := fixtureRegistration(e)
			reg.NativeOrigin = ""
			peerErr := RunReadinessPeer(ctx, remote, remote, e.Contract, reg, func(context.Context) (public.ProcessHostIdentity, error) {
				return public.ProcessHostIdentity{ScopeID: fixtureScope, BootID: boot}, nil
			}, func(PeerSession) error { return nil })
			_ = remote.Close()
			got := <-done
			inner.assertUnused(t)
			if peerErr != nil || got.err != nil || got.result != (ReadinessResult{ScopeID: fixtureScope, Build: e.Build}) {
				t.Fatalf("same native scope should prove readiness across a boot change, result=%+v coordinator=%v peer=%v", got.result, got.err, peerErr)
			}
		})
	}
}

type scopeObserverSpy struct {
	readinessSpy
	observed []ScopeChanged
	snapshot Enrollment
}

var _ ScopeChangeObserver = (*scopeObserverSpy)(nil)

func (a *scopeObserverSpy) OnScopeChanged(_ context.Context, e Enrollment, change ScopeChanged) error {
	a.observed = append(a.observed, change)
	a.snapshot = e
	return nil
}

func TestSessionReportsChangedScopeToCoordinator(t *testing.T) {
	e := readinessEnrollment()
	inner := &scopeObserverSpy{}
	reg := fixtureRegistration(e)
	reg.NativeOrigin = changedScope
	req := registrationRequest(t, reg)
	var in, out bytes.Buffer
	for _, frame := range []any{validInit(e), req, readinessLeaseRequest(t)} {
		writeFrame(t, &in, frame)
	}
	err := ServeSession(t.Context(), &in, &out, e, inner)
	inner.assertUnused(t)
	if len(inner.observed) != 1 || inner.observed[0] != (ScopeChanged{
		ExpectedScopeID: fixtureScope, PresentedScopeID: changedScope,
	}) || inner.snapshot.ID != e.ID || inner.snapshot.Revision != e.Revision || inner.snapshot.AuthorityEpoch != e.AuthorityEpoch {
		t.Error("live scope mismatch did not notify the store hook with the selected enrollment and both scopes")
	}
	assertScopeRefusal(t, out.Bytes(), err, req.RequestID)
}

func TestReadinessScopeChangeLeavesLiveEnrollmentUntouched(t *testing.T) {
	e := readinessEnrollment()
	r := fixtureRegistration(e)
	r.NativeOrigin = changedScope
	req := registrationRequest(t, r)
	inner := &scopeObserverSpy{readinessSpy: readinessSpy{activeKey: "current-client", existingHold: "hold-on-original-scope"}}
	result, wire, err := runReadinessFrames(t, e, inner, validInit(e), req)
	inner.assertUnused(t)
	if result != (ReadinessResult{}) || len(inner.observed) != 0 ||
		inner.activeKey != "current-client" || inner.existingHold != "hold-on-original-scope" {
		t.Error("failed preflight changed the live enrollment")
	}
	assertScopeRefusal(t, wire, err, req.RequestID)
}

func TestReadinessPeerRefusesHostedCredentialBeforeIdentity(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", redactionCanary)
	e := readinessEnrollment()
	var wire bytes.Buffer
	err := RunReadinessPeer(t.Context(), strings.NewReader(""), &wire, e.Contract, fixtureRegistration(e), func(context.Context) (public.ProcessHostIdentity, error) {
		t.Error("hosted credential reached native identity capture")
		return public.ProcessHostIdentity{}, nil
	}, func(PeerSession) error {
		t.Error("hosted credential reached ready")
		return nil
	})
	requireCode(t, err, "FLEET_WRONG_MODE")
	if wire.Len() != 0 {
		t.Fatal("wrong-mode readiness peer emitted a frame")
	}
	assertNoEcho(t, "", err)
}

func assertScopeRefusal(t *testing.T, wire []byte, err error, requestID string) {
	t.Helper()
	wireErr := refusal(t, wire, err, requestID)
	requireCode(t, wireErr, "FLEET_ENROLLMENT_MISMATCH")
	var protocolErr *transport.ProtocolError
	if !errors.As(wireErr, &protocolErr) || protocolErr.Message != "fleet session refused" || len(protocolErr.Details) != 0 ||
		bytes.Contains(wire, []byte(fixtureScope)) || bytes.Contains(wire, []byte(changedScope)) {
		t.Error("scope mismatch sent coordinator details to the peer")
	}
	var changed *ScopeChanged
	if !errors.As(err, &changed) {
		t.Fatalf("coordinator error lacked typed ScopeChanged outcome: %v", err)
	}
	if changed.ExpectedScopeID != fixtureScope || changed.PresentedScopeID != changedScope ||
		!strings.Contains(changed.Error(), "weft worker fleet re-enroll") {
		t.Errorf("scope change lacked the expected/presented scope or re-enroll remedy: %+v", changed)
	}
}

func readinessLeaseRequest(t *testing.T) transport.Request {
	t.Helper()
	params, err := json.Marshal(readinessLeaseParams())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := public.DecodeWorkerLeaseParamsForRecovery(params); err != nil {
		t.Fatalf("fixture lease request has invalid parameters: %v", err)
	}
	return transport.Request{Type: transport.TypeRequest, Component: daemonComponent, Method: public.MethodWorkerLease, Params: params, RequestID: "lease"}
}

func readinessLeaseParams() public.WorkerLeaseParams {
	return public.WorkerLeaseParams{
		RunContractVersion:  public.RunContractVersion,
		ProcessDrainVersion: public.ProcessDrainRecoveryVersion,
		ProcessHost:         public.ProcessHostIdentity{ScopeID: fixtureScope, BootID: fixtureBoot},
	}
}

func runReadinessFrames(t *testing.T, e Enrollment, inner Authority, frames ...any) (ReadinessResult, []byte, error) {
	t.Helper()
	var in, out bytes.Buffer
	for _, frame := range frames {
		if raw, ok := frame.(json.RawMessage); ok {
			in.Write(raw)
			in.WriteByte('\n')
			continue
		}
		writeFrame(t, &in, frame)
	}
	result, err := serveReadiness(t.Context(), &in, &out, e, inner)
	return result, out.Bytes(), err
}

// Inspect the request/response without the S1 convenience API, which refuses
// unsupported methods locally and would hide a coordinator-side lease leak.
func requestReadinessLease(ctx context.Context, session PeerSession) error {
	params, err := json.Marshal(readinessLeaseParams())
	if err != nil {
		return err
	}
	result, err := session.(*peer).exchange(ctx, public.MethodWorkerLease, params)
	if errorCode(err) != wantReadOnlyCode || len(result) != 0 {
		return fmt.Errorf("lease request = %s, %v; want fixed readiness refusal", result, err)
	}
	return nil
}

func readFixtureFrames(t *testing.T, wire []byte) [][]byte {
	t.Helper()
	reader := transport.NewReader(bytes.NewReader(wire), transport.WithRequiredTerminator())
	var frames [][]byte
	for {
		raw, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			return frames
		}
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, raw)
	}
}
