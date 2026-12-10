package fleetssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/fleetssh/fleetsshtest"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const (
	strictContract  = "strict-json-v1"
	redactionCanary = "rejected-fixture-secret-0791"
)

func TestMain(m *testing.M) {
	os.Exit(runtimeenv.Run(func() int {
		if dir := os.Getenv(fleetsshtest.PeerDirEnv); dir != "" {
			return runSSHPeerFixture(dir)
		}
		if err := os.Unsetenv("WEFT_WORKER_CREDENTIAL"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return m.Run()
	}))
}

func fixtureEnrollment() Enrollment {
	return Enrollment{
		ID: "enrollment-1", Project: "project-1", Build: "build-1",
		Contract: transport.ProtocolVersion, Profile: "headless", NativeOrigin: "native-1",
		Revision: 9, AuthorityEpoch: 17,
		Worker: daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{
			WorkerID: "worker-1", Engines: []string{"fake"}, MaxParallel: 1,
		}},
	}
}

func fixtureRegistration(e Enrollment) Registration {
	return Registration{EnrollmentID: e.ID, Build: e.Build, Profile: e.Profile, NativeOrigin: e.NativeOrigin, Worker: e.Worker}
}

type fixtureAuthority struct {
	revoked       bool
	registrations []Registration
	bindings      []SessionBinding
	calls         int
	disconnected  []SessionBinding
	grantOwner    string
	onRequest     func() error
}

func (a *fixtureAuthority) Register(_ context.Context, e Enrollment, r Registration) (string, error) {
	a.registrations = append(a.registrations, r)
	if a.revoked {
		return "", &transport.ProtocolError{Code: "FLEET_ENROLLMENT_REVOKED", Message: "enrollment revoked"}
	}
	if !reflect.DeepEqual(e, fixtureEnrollment()) || !reflect.DeepEqual(r, fixtureRegistration(e)) {
		return "", errors.New("unexpected enrollment or registration at authority")
	}
	return fmt.Sprintf("authority-session-%d", len(a.registrations)), nil
}

func (a *fixtureAuthority) Request(_ context.Context, binding SessionBinding, req transport.Request) (json.RawMessage, error) {
	a.calls++
	a.bindings = append(a.bindings, binding)
	if req.Method != daemonproto.MethodWorkerHeartbeat {
		return nil, errors.New("unexpected fixture method")
	}
	if a.onRequest != nil {
		if err := a.onRequest(); err != nil {
			return nil, err
		}
	}
	if binding.Instance == "" || binding.EnrollmentID != "enrollment-1" || binding.Project != "project-1" || binding.Revision != 9 || binding.AuthorityEpoch != 17 {
		return nil, errors.New("request lacked its registered channel binding")
	}
	if a.grantOwner == "" {
		a.grantOwner = binding.Instance
	}
	return json.Marshal(fixtureReply{Ready: true, HasGrant: a.grantOwner == binding.Instance})
}

func (a *fixtureAuthority) Disconnect(binding SessionBinding) {
	a.disconnected = append(a.disconnected, binding)
}

type fixtureReply struct {
	Ready    bool `json:"ready"`
	HasGrant bool `json:"has_grant"`
}

func fixtureCall(ctx context.Context, p PeerSession) (fixtureReply, error) {
	raw, err := p.Call(ctx, daemonproto.MethodWorkerHeartbeat, nil)
	if err != nil {
		return fixtureReply{}, err
	}
	var reply fixtureReply
	err = jsonstrict.Decode(raw, &reply)
	return reply, err
}

func requireCode(t *testing.T, err error, want string) {
	t.Helper()
	var typed interface{ ErrorCode() string }
	if !errors.As(err, &typed) || typed.ErrorCode() != want {
		t.Fatalf("refusal = %v, want typed %s", err, want)
	}
}

func TestSessionRegisterOpensPollGate(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	e := fixtureEnrollment()
	a := &fixtureAuthority{}
	local, remote := fixturePipe(t, ctx)
	done := make(chan error, 1)
	go func() {
		defer func() { _ = local.Close() }()
		done <- ServeSession(ctx, local, local, e, a)
	}()
	var instance string
	var reply fixtureReply
	err := RunPeer(ctx, remote, remote, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(context.Context) error { return nil }}, func(p PeerSession) error {
		instance = p.Instance()
		var err error
		reply, err = fixtureCall(ctx, p)
		return err
	})
	_ = remote.Close()
	serverErr := <-done
	if err != nil || (serverErr != nil && !errors.Is(serverErr, io.EOF)) {
		t.Fatalf("init/register/request exchange failed: peer=%v coordinator=%v", err, serverErr)
	}
	if instance != "authority-session-1" || !reply.Ready || len(a.registrations) != 1 || a.calls != 1 || len(a.bindings) != 1 || len(a.disconnected) != 1 || a.disconnected[0] != a.bindings[0] {
		t.Fatalf("registered session did not complete one channel-bound request and disconnect, instance=%q ready=%v registrations=%d requests=%d disconnects=%d", instance, reply.Ready, len(a.registrations), a.calls, len(a.disconnected))
	}
}

func TestSessionRefusesBeforeLease(t *testing.T) {
	for _, tc := range []struct {
		name, code      string
		change          func(*transport.InitMessage, *Registration, *fixtureAuthority)
		reachesRegister bool
	}{
		{"revoked", "FLEET_ENROLLMENT_REVOKED", func(_ *transport.InitMessage, _ *Registration, a *fixtureAuthority) { a.revoked = true }, true},
		{"build", "FLEET_BUILD_MISMATCH", func(_ *transport.InitMessage, r *Registration, _ *fixtureAuthority) { r.Build = "other-build" }, false},
		{"exact-contract", "FLEET_CONTRACT_MISMATCH", func(i *transport.InitMessage, _ *Registration, _ *fixtureAuthority) { i.ProtocolVersion = "1.1" }, false},
		{"missing-strict-contract", "FLEET_CONTRACT_MISMATCH", func(i *transport.InitMessage, _ *Registration, _ *fixtureAuthority) {
			delete(i.Capabilities, strictContract)
		}, false},
		{"enrollment", "FLEET_ENROLLMENT_MISMATCH", func(_ *transport.InitMessage, r *Registration, _ *fixtureAuthority) {
			r.EnrollmentID = "other-enrollment"
		}, false},
		{"profile", "FLEET_ENROLLMENT_MISMATCH", func(_ *transport.InitMessage, r *Registration, _ *fixtureAuthority) { r.Profile = "other-profile" }, false},
		{"native-origin", "FLEET_ENROLLMENT_MISMATCH", func(_ *transport.InitMessage, r *Registration, _ *fixtureAuthority) {
			r.NativeOrigin = "other-native-origin"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fixtureEnrollment()
			a := &fixtureAuthority{}
			init, reg := validInit(e), fixtureRegistration(e)
			tc.change(&init, &reg, a)
			req := registrationRequest(t, reg)
			out, err := serveFrames(t, e, a, init, req, pollRequest())
			requireCode(t, refusal(t, out, err, req.RequestID), tc.code)
			if a.calls != 0 || (len(a.registrations) == 1) != tc.reachesRegister || len(a.registrations) > 1 {
				t.Fatalf("authority saw %d registration and %d poll calls", len(a.registrations), a.calls)
			}
		})
	}
}

func TestPeerRefusesHostedCredential(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", redactionCanary)
	e := fixtureEnrollment()
	var wire bytes.Buffer
	err := RunPeer(t.Context(), strings.NewReader(""), &wire, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(context.Context) error { return nil }}, func(PeerSession) error {
		t.Error("hosted peer reached ready")
		return nil
	})
	requireCode(t, err, "FLEET_WRONG_MODE")
	if wire.Len() != 0 || strings.Contains(fmt.Sprint(err), redactionCanary) {
		t.Fatal("wrong-mode refusal emitted frames or credential value")
	}
}

func TestPollRequiresWorkerRegister(t *testing.T) {
	e := fixtureEnrollment()
	a := &fixtureAuthority{}
	poll := pollRequest()
	out, err := serveFrames(t, e, a, validInit(e), poll)
	if a.calls != 0 {
		t.Fatalf("pre-register poll reached authority %d times", a.calls)
	}
	requireCode(t, refusal(t, out, err, poll.RequestID), daemonproto.CodeNotRegistered)
}

func TestCoordinatorStrictFramesNoEcho(t *testing.T) {
	for _, tc := range []struct {
		name       string
		edit       func(transport.Request) any
		want       string
		correlated bool
	}{
		{"malformed", func(transport.Request) any { return nil }, transport.ProtocolCodeInvalidMessage, false},
		{"unknown-envelope", func(r transport.Request) any {
			return struct {
				transport.Request
				Unknown string `json:"rejected_fixture_field"`
			}{r, redactionCanary}
		}, transport.ProtocolCodeInvalidRequest, true},
		{"unknown-register-field", func(r transport.Request) any {
			r.Params = addJSON(r.Params, `,"rejected_fixture_field":"`+redactionCanary+`"`)
			return r
		}, transport.ProtocolCodeInvalid, true},
		{"unknown-worker-identity-field", func(r transport.Request) any {
			r.Params = bytes.Replace(r.Params, []byte(`"worker_id":`), []byte(`"rejected_fixture_field":"`+redactionCanary+`","worker_id":`), 1)
			return r
		}, transport.ProtocolCodeInvalid, true},
		{"duplicate-register-field", func(r transport.Request) any {
			r.Params = addJSON(r.Params, `,"profile":"`+redactionCanary+`"`)
			return r
		}, transport.ProtocolCodeInvalid, true},
		{"case-aliased-register-field", func(r transport.Request) any {
			r.Params = addJSON(r.Params, `,"Profile":"`+redactionCanary+`"`)
			return r
		}, transport.ProtocolCodeInvalid, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &fixtureAuthority{}
			e := fixtureEnrollment()
			reg := registrationRequest(t, fixtureRegistration(e))
			var in, out bytes.Buffer
			writeFrame(t, &in, validInit(e))
			if malformed := tc.edit(reg); malformed != nil {
				writeFrame(t, &in, malformed)
				writeFrame(t, &in, pollRequest())
			} else {
				// A deliberately invalid JSON line cannot be emitted by WriteFrame.
				in.WriteString(`{"type":"request","request_id":"register","malformed":"` + redactionCanary + "\n")
			}
			err := ServeSession(t.Context(), &in, &out, e, a)
			assertNoEcho(t, out.String(), err)
			id := ""
			if tc.correlated {
				id = reg.RequestID
			}
			requireCode(t, refusal(t, out.Bytes(), err, id), tc.want)
			if a.calls != 0 || len(a.registrations) != 0 {
				t.Fatal("invalid frame reached enrollment or polling authority")
			}
		})
	}
}

func TestPeerStrictRegistrationReply(t *testing.T) {
	e := fixtureEnrollment()
	for _, tc := range []struct {
		name, id, result string
	}{
		{"unknown-field", "register", `{"session_instance":"authority-session-1","rejected_fixture_field":"` + redactionCanary + `"}`},
		{"wrong-id", "unmatched", `{"session_instance":"` + redactionCanary + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			local, remote := fixturePipe(t, ctx)
			peerDone := make(chan error, 1)
			go func() {
				defer func() { _ = remote.Close() }()
				peerDone <- RunPeer(ctx, remote, remote, e.Contract, fixtureRegistration(e), PeerOptions{Prune: func(context.Context) error { return nil }}, func(PeerSession) error {
					return errors.New("INVALID_REPLY_REACHED_READY")
				})
			}()
			reader := transport.NewReader(local, transport.WithRequiredTerminator())
			initFrame, err := reader.ReadFrame()
			if err != nil {
				t.Fatalf("read peer init: %v (peer: %v)", err, <-peerDone)
			}
			var init transport.InitMessage
			if err := jsonstrict.Decode(initFrame, &init); err != nil || init.Type != transport.TypeInit || init.ProtocolVersion != e.Contract || !init.Capabilities[strictContract] {
				t.Fatalf("peer init = %+v, decode: %v", init, err)
			}
			writeFrame(t, local, transport.InitResponse{Type: transport.TypeInitResponse, Name: "fixture", Version: "1", Components: []string{"daemon"}, ProtocolVersion: e.Contract})
			frame, err := reader.ReadFrame()
			if err != nil {
				t.Fatalf("read worker_register: %v", err)
			}
			var req transport.Request
			if err := jsonstrict.Decode(frame, &req); err != nil || req.Method != daemonproto.MethodWorkerRegister {
				t.Fatalf("expected worker_register before ready, decode: %v", err)
			}
			id := req.RequestID
			if tc.id == "unmatched" {
				id += "-wrong"
			}
			writeFrame(t, local, transport.Response{Type: transport.TypeResponse, RequestID: id, Result: json.RawMessage(tc.result)})
			err = <-peerDone
			var networkError net.Error
			if err == nil || ctx.Err() != nil || errors.Is(err, io.EOF) || (errors.As(err, &networkError) && networkError.Timeout()) || strings.Contains(err.Error(), "INVALID_REPLY_REACHED_READY") {
				t.Fatalf("peer failed to reject invalid registration reply at decode/correlation: %v", err)
			}
			assertNoEcho(t, "", err)
		})
	}
}

func validInit(e Enrollment) transport.InitMessage {
	return transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: e.Contract, Capabilities: map[string]bool{strictContract: true}}
}

func registrationRequest(t *testing.T, reg Registration) transport.Request {
	t.Helper()
	params, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	return transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: daemonproto.MethodWorkerRegister, Params: params, RequestID: "register"}
}

func pollRequest() transport.Request {
	return transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: daemonproto.MethodWorkerHeartbeat, RequestID: "poll"}
}

func addJSON(raw json.RawMessage, suffix string) json.RawMessage {
	return json.RawMessage(string(raw[:len(raw)-1]) + suffix + "}")
}

func writeFrame(t *testing.T, out io.Writer, value any) {
	t.Helper()
	if err := transport.NewWriter(out).WriteFrame(value); err != nil {
		t.Fatalf("write fixture frame: %v", err)
	}
}

func serveFrames(t *testing.T, e Enrollment, a *fixtureAuthority, frames ...any) ([]byte, error) {
	t.Helper()
	var in, out bytes.Buffer
	for _, frame := range frames {
		writeFrame(t, &in, frame)
	}
	err := ServeSession(t.Context(), &in, &out, e, a)
	return out.Bytes(), err
}

// A validated request may receive a correlated refusal. An invalid envelope
// must close without reflecting an untrusted request ID.
func refusal(t *testing.T, wire []byte, serveErr error, id string) error {
	t.Helper()
	reader := transport.NewReader(bytes.NewReader(wire), transport.WithRequiredTerminator())
	var refused *transport.ProtocolError
	for {
		frame, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("invalid response framing: %v", err)
		}
		typ, err := reader.PeekType(frame)
		if err != nil {
			t.Fatal(err)
		}
		if typ == transport.TypeInitResponse {
			continue
		}
		var resp transport.Response
		if err := jsonstrict.Decode(frame, &resp); err != nil || resp.Type != transport.TypeResponse || id == "" || resp.RequestID != id || resp.Error == nil || len(resp.Result) != 0 || refused != nil {
			t.Fatalf("expected one correlated refusal without result, decode error: %v", err)
		}
		refused = resp.Error
	}
	if refused != nil {
		return refused
	}
	if serveErr == nil || errors.Is(serveErr, io.EOF) {
		t.Fatal("session ended without a refusal")
	}
	return serveErr
}

func assertNoEcho(t *testing.T, wire string, err error) {
	t.Helper()
	for _, secret := range []string{redactionCanary, "rejected_fixture_field"} {
		if strings.Contains(wire, secret) || strings.Contains(fmt.Sprint(err), secret) {
			t.Fatal("refusal disclosed a rejected value or field name")
		}
	}
}

func fixturePipe(t *testing.T, ctx context.Context) (net.Conn, net.Conn) {
	t.Helper()
	left, right := net.Pipe()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("fixture pipe requires finite deadline")
	}
	for _, conn := range []net.Conn{left, right} {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	return left, right
}
