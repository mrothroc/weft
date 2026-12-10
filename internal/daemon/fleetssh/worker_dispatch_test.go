package fleetssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	joint "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

const fixtureTTL = 2 * time.Second

var fleetSelection = joint.WorkerLeaseParams{
	RunContractVersion: 1, ProcessDrainVersion: joint.ProcessDrainRecoveryVersion,
	ProcessHost: joint.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)},
}

type fleetGrant struct {
	lease       joint.WorkerLeaseResult
	owner       SessionBinding
	requestID   string
	issuedUntil time.Duration
	expiry      time.Duration
	fenced      bool
}

type fleetCall struct {
	session SessionBinding
	method  string
}

type fleetAuthority struct {
	mu           sync.Mutex
	nextSession  int
	generation   uint64
	now          time.Duration
	grant        *fleetGrant
	calls        []fleetCall
	drainReports int
	settled      bool
	taskless     bool
	empty        bool
	disconnected chan SessionBinding
	renewExpiry  map[string]time.Duration
}

func (a *fleetAuthority) Register(context.Context, Enrollment, Registration) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.nextSession++
	return fmt.Sprintf("authority-session-%d", a.nextSession), nil
}

func (a *fleetAuthority) Request(_ context.Context, session SessionBinding, req transport.Request) (json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, fleetCall{session, req.Method})
	switch req.Method {
	case joint.MethodWorkerLease:
		selection, err := joint.DecodeWorkerLeaseParamsForRecovery(req.Params)
		if err != nil {
			return nil, err
		}
		if a.grant != nil && a.grant.owner == session && a.grant.requestID == req.RequestID && !a.grant.fenced {
			if a.now >= a.grant.issuedUntil {
				return nil, refusalCode(joint.CodeLeaseLost)
			}
			return json.Marshal(joint.FleetLeaseResult{Version: 1, Grant: &a.grant.lease, Remaining: a.grant.issuedUntil - a.now})
		}
		if a.empty || a.grant != nil && (a.now < a.grant.expiry || !a.settled) {
			return json.Marshal(joint.FleetLeaseResult{Version: 1, NoWork: true})
		}
		a.generation++
		ref := executor.LeaseRef{Token: fmt.Sprintf("acquisition-%d", a.generation), Generation: fmt.Sprint(a.generation)}
		lease := joint.WorkerLeaseResult{
			RunContractVersion: 1, ExecutionID: fmt.Sprintf("execution-%d", a.generation),
			LeaseToken: ref.Token, LeaseGeneration: ref.Generation, LeaseTimeout: fixtureTTL,
			Run: executor.RunBinding{
				RunID: "run-fixture", Attempt: a.generation, Lease: ref, Placement: "pool",
				DispatchedAt: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC),
			},
		}
		if !a.taskless {
			lease.TaskID = "fixture-task"
			lease.TaskSpec = json.RawMessage(`{"prompt":"fixture"}`)
		}
		joint.CaptureWorkerLeaseSelection(&lease, selection.ProcessDrainVersion, selection.ProcessHost)
		expiry := a.now + fixtureTTL
		a.grant = &fleetGrant{lease: lease, owner: session, requestID: req.RequestID, issuedUntil: expiry, expiry: expiry}
		a.settled = false
		a.renewExpiry = make(map[string]time.Duration)
		return json.Marshal(joint.FleetLeaseResult{Version: 1, Grant: &lease, Remaining: a.grant.expiry - a.now})
	case joint.MethodWorkerLeaseLost:
		a.drainReports++
		return nil, errors.New("unexpected process settlement report")
	}

	// The test authority enforces expiry and disconnect fencing. It deliberately
	// leaves request-to-grant identity checks to the dispatch seam under test.
	// An admitted stale generation would reach this code and mutate the grant.
	if a.grant == nil || a.grant.fenced || a.now >= a.grant.expiry {
		return nil, refusalCode(joint.CodeLeaseLost)
	}
	binding, err := decodeFixtureEffect(req)
	if err != nil {
		return nil, err
	}
	ack := joint.FleetWorkerAck{Version: 1, WorkerExecutionBinding: binding}
	switch req.Method {
	case joint.MethodWorkerRenew:
		key := session.Instance + "/" + req.RequestID
		expiry, replay := a.renewExpiry[key]
		if !replay {
			expiry = a.now + fixtureTTL
			a.renewExpiry[key] = expiry
			a.grant.expiry = expiry
		}
		return json.Marshal(joint.FleetRenewalAck{FleetWorkerAck: ack, Remaining: expiry - a.now})
	case joint.MethodWorkerDecline, joint.MethodWorkerComplete, joint.MethodWorkerFail, joint.MethodWorkerEscalate:
		a.grant = nil
	}
	return json.Marshal(ack)
}

func decodeFixtureEffect(req transport.Request) (joint.WorkerExecutionBinding, error) {
	switch req.Method {
	case host.MethodWorkerAck:
		p, err := host.DecodeWorkerAckParams(req.Params)
		return p.WorkerExecutionBinding, err
	case host.MethodWorkerProgress:
		p, err := host.DecodeWorkerProgressParams(req.Params)
		return p.WorkerExecutionBinding, err
	case joint.MethodWorkerRenew:
		return joint.DecodeWorkerRenewParams(req.Params)
	case joint.MethodWorkerDecline:
		return joint.DecodeWorkerDeclineParams(req.Params)
	case joint.MethodWorkerComplete:
		p, err := joint.DecodeWorkerCompleteParams(req.Params)
		return p.WorkerExecutionBinding, err
	case joint.MethodWorkerFail:
		p, err := joint.DecodeWorkerFailParams(req.Params)
		return p.WorkerExecutionBinding, err
	case joint.MethodWorkerEscalate:
		p, err := joint.DecodeWorkerEscalateParams(req.Params)
		return p.WorkerExecutionBinding, err
	default:
		return joint.WorkerExecutionBinding{}, errors.New("unexpected effect method at test authority")
	}
}

func (a *fleetAuthority) Disconnect(session SessionBinding) {
	a.mu.Lock()
	if a.grant != nil && a.grant.owner == session {
		a.grant.fenced = true
	}
	a.mu.Unlock()
	if a.disconnected != nil {
		a.disconnected <- session
	}
}

func (a *fleetAuthority) snapshot() ([]fleetCall, fleetGrant, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var grant fleetGrant
	if a.grant != nil {
		grant = *a.grant
	}
	return append([]fleetCall(nil), a.calls...), grant, a.drainReports
}

func (a *fleetAuthority) advance(d time.Duration, settled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.now += d
	a.settled = settled
}

func fleetMarshal(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func fleetRequest(method string, params json.RawMessage) transport.Request {
	return transport.Request{Type: transport.TypeRequest, Component: daemonComponent, Method: method, RequestID: "worker-request", Params: params}
}

// Use the existing S1 frame owner to exercise the coordinator independently
// of any local validation the production peer adds.
func rawWorkerPeer(t *testing.T, ctx context.Context, a Authority) (*sessionFrames, string, func()) {
	t.Helper()
	server, peer := fixturePipe(t, ctx)
	done := make(chan error, 1)
	e := fixtureEnrollment()
	go func() {
		done <- ServeSession(ctx, server, server, e, a)
		_ = server.Close()
	}()
	wire := newFrames(peer, peer)
	if err := wire.write(ctx, validInit(e)); err != nil {
		t.Fatal(err)
	}
	var init transport.InitResponse
	if raw, err := wire.read(ctx); err != nil || !decodeFrame(raw, &init) || init.Type != transport.TypeInitResponse {
		t.Fatalf("fixture init: %v", err)
	}
	register := registrationRequest(t, fixtureRegistration(e))
	resp := exchangeWorkerFrame(t, ctx, wire, register)
	var registered RegisterResult
	if !decodeFrame(resp.Result, &registered) || registered.SessionInstance == "" {
		t.Fatal("fixture did not receive its authenticated session binding")
	}
	return wire, registered.SessionInstance, func() {
		_ = peer.Close()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("coordinator did not exit after peer closed")
		}
	}
}

func exchangeWorkerFrame(t *testing.T, ctx context.Context, wire *sessionFrames, req transport.Request) transport.Response {
	t.Helper()
	if err := wire.write(ctx, req); err != nil {
		t.Fatalf("write %s fixture frame: %v", req.Method, err)
	}
	raw, err := wire.read(ctx)
	if err != nil {
		t.Fatalf("read %s fixture reply: %v", req.Method, err)
	}
	var resp transport.Response
	if !decodeFrame(raw, &resp) || resp.Type != transport.TypeResponse || resp.RequestID != req.RequestID {
		t.Fatalf("invalid response envelope for %s", req.Method)
	}
	return resp
}

func bindingContext(ctx context.Context, lease *executor.TaskLease) context.Context {
	return executor.WithLeaseBinding(ctx, executor.LeaseBinding{
		Run: lease.Run, Lease: lease.Run.Lease, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID,
	})
}

func rawWorkerLease(t *testing.T, ctx context.Context, wire *sessionFrames) joint.FleetLeaseResult {
	t.Helper()
	res := exchangeWorkerFrame(t, ctx, wire, fleetRequest(joint.MethodWorkerLease, fleetMarshal(t, fleetSelection)))
	if res.Error != nil {
		t.Fatalf("valid fleet lease request refused: %v", res.Error)
	}
	lease, err := joint.DecodeFleetLeaseResult(res.Result, fleetSelection)
	if err != nil {
		t.Fatalf("decode valid fleet lease reply: %v", err)
	}
	return lease
}

func TestWorkerRequestStrictRefusals(t *testing.T) {
	e := fixtureEnrollment()
	good := fleetMarshal(t, fleetSelection)
	// Malformed worker progress uses the retained canonical worker codec.
	progress := json.RawMessage(`{"lease_token":"fixture","percentage":1,"message":"ok"}`)
	req := fleetRequest(host.MethodWorkerProgress, progress)
	absolute := struct {
		transport.Request
		Deadline string `json:"deadline"`
	}{req, "2026-12-05T00:00:00Z"}
	for _, tc := range []struct {
		name    string
		frame   any
		want    string
		tooLong bool
	}{
		{"unknown_field", fleetRequest(joint.MethodWorkerLease, addJSON(good, `,"rejected_fixture_field":"`+redactionCanary+`"`)), transport.ProtocolCodeInvalid, false},
		{"duplicate_field", fleetRequest(host.MethodWorkerProgress, addJSON(progress, `,"message":"`+redactionCanary+`"`)), transport.ProtocolCodeInvalid, false},
		{"case_alias", fleetRequest(host.MethodWorkerProgress, json.RawMessage(`{"lease_token":"fixture","percentage":1,"Message":"`+redactionCanary+`"}`)), transport.ProtocolCodeInvalid, false},
		{"identity_in_request", fleetRequest(joint.MethodWorkerLease, addJSON(good, `,"session_instance":"`+redactionCanary+`"`)), transport.ProtocolCodeInvalid, false},
		{"absolute_deadline", absolute, transport.ProtocolCodeInvalidRequest, false},
		{"unknown_method", fleetRequest(redactionCanary, good), codeMethodNotSupported, false},
		{"oversize", nil, transport.ProtocolCodeFrameTooLarge, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &fleetAuthority{}
			var in, out bytes.Buffer
			writeFrame(t, &in, validInit(e))
			writeFrame(t, &in, registrationRequest(t, fixtureRegistration(e)))
			if tc.tooLong {
				in.WriteString(`{"type":"request","request_id":"worker-request","component":"daemon","method":"worker_progress","params":{"message":"`)
				in.WriteString(redactionCanary)
				in.WriteString(strings.Repeat("x", transport.DefaultMaxFrameBytes))
				in.WriteString("\"}}\n")
			} else {
				writeFrame(t, &in, tc.frame)
			}
			err := ServeSession(t.Context(), &in, &out, e, a)
			calls, _, _ := a.snapshot()
			if len(calls) != 0 {
				t.Errorf("malformed request reached authority %d times", len(calls))
			}
			assertNoEcho(t, out.String(), err)
			// Inspect the refusal after init and registration, when an intact
			// envelope allows a correlated response.
			lines := bytes.SplitN(out.Bytes(), []byte("\n"), 3)
			if len(lines) != 3 {
				t.Fatal("fixture registration did not finish")
			}
			requireCode(t, refusal(t, lines[2], err, "worker-request"), tc.want)
		})
	}
}

func TestWorkerGrantFenceBeforeAuthority(t *testing.T) {
	for _, variant := range []string{"foreign_session", "wrong_run", "wrong_attempt", "wrong_acquisition", "stale_generation"} {
		t.Run(variant, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			a := &fleetAuthority{}
			owner, ownerID, closeOwner := rawWorkerPeer(t, ctx, a)
			defer closeOwner()
			grant := rawWorkerLease(t, ctx, owner)
			if grant.Grant == nil {
				t.Fatal("authority did not issue a grant")
			}
			lease := grant.Grant.ToTaskLease()
			wire := owner
			if variant == "foreign_session" {
				other, otherID, closeOther := rawWorkerPeer(t, ctx, a)
				defer closeOther()
				if otherID == ownerID {
					t.Fatal("fixture sessions must be distinct")
				}
				wire = other
			}
			binding := joint.BindingFromContext(bindingContext(ctx, &lease))
			switch variant {
			case "wrong_run":
				binding.Run.RunID = redactionCanary
			case "wrong_attempt":
				binding.Run.Attempt++
			case "wrong_acquisition":
				binding.Lease.Token = redactionCanary
				binding.Run.Lease.Token = redactionCanary
			case "stale_generation":
				binding.Lease.Generation = redactionCanary
				binding.Run.Lease.Generation = redactionCanary
			}
			req := joint.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: binding.Lease.Token}
			res := exchangeWorkerFrame(t, ctx, wire, fleetRequest(joint.MethodWorkerComplete, fleetMarshal(t, req)))
			calls, held, _ := a.snapshot()
			if len(calls) != 1 || held.owner.Instance != ownerID {
				t.Error("invalid terminal report reached authority or changed the grant")
			}
			assertNoEcho(t, string(fleetMarshal(t, res)), res.Error)
			requireCode(t, res.Error, joint.CodeLeaseLost)
		})
	}
}

func TestWorkerGrantAndRenewRetriesKeepOriginalExpiry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &fleetAuthority{}
	wire, _, closePeer := rawWorkerPeer(t, ctx, a)
	defer closePeer()
	grant := rawWorkerLease(t, ctx, wire)
	if grant.Grant == nil {
		t.Fatal("authority did not issue a grant")
	}
	lease := grant.Grant.ToTaskLease()
	binding := joint.BindingFromContext(bindingContext(ctx, &lease))
	req := fleetRequest(joint.MethodWorkerRenew, fleetMarshal(t, binding))
	req.RequestID = "renew-operation"
	a.advance(200*time.Millisecond, false)
	replay := rawWorkerLease(t, ctx, wire)
	if replay.Grant == nil || !replay.Grant.Run.Equal(lease.Run) || replay.Remaining != fixtureTTL-200*time.Millisecond {
		t.Fatal("grant replay changed the acquisition or its original expiry")
	}
	renew := func() time.Duration {
		resp := exchangeWorkerFrame(t, ctx, wire, req)
		if resp.Error != nil {
			t.Fatalf("renewal refused: %v", resp.Error)
		}
		ack, err := joint.DecodeFleetRenewalAck(resp.Result, binding)
		if err != nil {
			t.Fatalf("decode renewal: %v", err)
		}
		return ack.Remaining
	}
	if got := renew(); got != fixtureTTL {
		t.Fatalf("first renewal remaining = %v, want %v", got, fixtureTTL)
	}
	const delay = 400 * time.Millisecond
	a.advance(delay, false)
	if got := renew(); got != fixtureTTL-delay {
		t.Fatalf("renewal replay remaining = %v, want original expiry minus %v", got, delay)
	}
	_, held, _ := a.snapshot()
	if held.expiry != fixtureTTL+200*time.Millisecond {
		t.Fatal("replay extended the coordinator's committed expiry")
	}
}

func isQuietSessionEnd(err error) bool {
	return err == nil || errors.Is(err, io.EOF)
}
