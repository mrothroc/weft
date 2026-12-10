package fleetssh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/procidentity"
)

const (
	diagnosticMethod   = "fleet_readiness_diagnostic"
	diagnosticCap      = "fleet-readiness-diagnostic-v1"
	wantDiagnosticCode = "FLEET_NATIVE_IDENTITY_UNAVAILABLE"
)

// The diagnostic carries the source OS's errno number; these sources are Linux
// paths, so the fixture uses Linux numbering and wording on every coordinator OS.
const (
	linuxENOENT = 2
	linuxEIO    = 5
)

func fixtureMachineDiagnostic() procidentity.MachineIdentityDiagnostic {
	return procidentity.MachineIdentityDiagnostic{Sources: []procidentity.MachineIdentitySource{
		{Path: "/etc/machine-id", Reason: procidentity.MachineIdentityOpenErrno, Errno: linuxENOENT},
		{Path: "/var/lib/dbus/machine-id", Reason: procidentity.MachineIdentityReadErrno, Errno: linuxEIO},
		{Path: "/etc/weft/host-id", Reason: procidentity.MachineIdentityTooLong, ByteLimit: 33},
	}}
}

func fixtureMachineDiagnosticText() string {
	return "native process host source unavailable: /etc/machine-id: no such file or directory" +
		"; /var/lib/dbus/machine-id: input/output error; /etc/weft/host-id: content exceeds 33 bytes"
}

func TestReadinessDiagnosticStrictBoundary(t *testing.T) {
	valid, err := json.Marshal(fixtureMachineDiagnostic())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		params json.RawMessage
		want   string
	}{
		{"valid", valid, wantDiagnosticCode},
		{"unknown_field", addJSON(valid, `,"rejected_fixture_field":"`+redactionCanary+`"`), transport.ProtocolCodeInvalid},
		{"unknown_code", bytes.Replace(valid, []byte(`"open_errno"`), []byte(`"`+redactionCanary+`"`), 1), transport.ProtocolCodeInvalid},
		{"unrecognized_path", bytes.Replace(valid, []byte("/etc/machine-id"), []byte(redactionCanary), 1), transport.ProtocolCodeInvalid},
		{"invalid_operand", bytes.Replace(valid, []byte(`"byte_limit":33`), []byte(`"byte_limit":9999`), 1), transport.ProtocolCodeInvalid},
		{"extra_source", bytes.Replace(valid, []byte(`]}`), []byte(`,{"path":"/etc/machine-id","reason":"not_exist"}]}`), 1), transport.ProtocolCodeInvalid},
		{"raw_cause", json.RawMessage(`"` + redactionCanary + `"`), transport.ProtocolCodeInvalid},
		{"oversize", append(append([]byte{'{'}, bytes.Repeat([]byte{' '}, 4096)...), valid[1:]...), transport.ProtocolCodeInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := readinessEnrollment()
			init := validInit(e)
			init.Capabilities[diagnosticCap] = true
			req := transport.Request{Type: transport.TypeRequest, Component: daemonComponent, Method: diagnosticMethod, Params: tc.params, RequestID: "identity"}
			inner := &readinessSpy{}
			// A status is terminal. Even a valid registration already queued behind it must not run.
			var frame any = req
			if tc.name == "oversize" {
				// Keep valid JSON with padding below the transport frame limit and above the diagnostic limit.
				frame = json.RawMessage(`{"type":"request","component":"daemon","method":"` + diagnosticMethod +
					`","request_id":"identity","params":` + string(tc.params) + `}`)
			}
			result, wire, err := runReadinessFrames(t, e, inner, init, frame, req, registrationRequest(t, fixtureRegistration(e)))
			inner.assertUnused(t)
			assertNoEcho(t, string(wire), err)
			if result != (ReadinessResult{}) {
				t.Errorf("diagnostic status yielded readiness: %+v", result)
			}
			requireCode(t, err, tc.want)
			wireErr := refusal(t, wire, err, req.RequestID)
			requireCode(t, wireErr, tc.want)
			var typed *ReadinessDiagnosticRefusal
			if tc.name == "valid" {
				assertReadinessDiagnostic(t, err)
				if strings.Contains(string(wire), fixtureMachineDiagnosticText()) || len(readFixtureFrames(t, wire)) != 2 {
					t.Error("diagnostic status must produce one fixed refusal after init")
				}
			} else {
				if errors.As(err, &typed) {
					t.Error("invalid status became a rendered native diagnostic")
				}
				for _, refusal := range []error{err, wireErr} {
					var protocolErr *transport.ProtocolError
					if !errors.As(refusal, &protocolErr) || protocolErr.Message != "fleet session refused" || len(protocolErr.Details) != 0 {
						t.Error("invalid status refusal exposed parser text or details")
					}
				}
			}
		})
	}
}

func TestReadinessDiagnosticRequiresNegotiation(t *testing.T) {
	e := readinessEnrollment()
	params, err := json.Marshal(fixtureMachineDiagnostic())
	if err != nil {
		t.Fatal(err)
	}
	req := transport.Request{Type: transport.TypeRequest, Component: daemonComponent, Method: diagnosticMethod, Params: params, RequestID: "identity"}
	inner := &readinessSpy{}
	result, wire, err := runReadinessFrames(t, e, inner, validInit(e), req)
	inner.assertUnused(t)
	var typed *ReadinessDiagnosticRefusal
	if err == nil || errors.As(err, &typed) || result != (ReadinessResult{}) ||
		bytes.Contains(wire, []byte(fixtureMachineDiagnosticText())) ||
		strings.Contains(err.Error(), fixtureMachineDiagnosticText()) {
		t.Fatal("readiness processed a diagnostic without the status capability")
	}
}

func TestReadinessPeerSendsOneTypedStatus(t *testing.T) {
	e := readinessEnrollment()
	var in, out bytes.Buffer
	writeFrame(t, &in, transport.InitResponse{
		Type: transport.TypeInitResponse, Name: "weft-fleet", Version: "1",
		Components: []string{daemonComponent}, ProtocolVersion: e.Contract,
	})
	writeFrame(t, &in, transport.Response{
		Type: transport.TypeResponse, RequestID: "1",
		Error: &transport.ProtocolError{Code: wantDiagnosticCode, Message: "fleet session refused"},
	})
	err := RunReadinessPeer(t.Context(), &in, &out, e.Contract, fixtureRegistration(e),
		readinessFixtureProbe("identity-failure"), func(PeerSession) error {
			t.Error("identity failure reached the ready callback")
			return nil
		})
	assertPeerDiagnosticFrames(t, out.Bytes(), err)
	requireCode(t, err, wantDiagnosticCode)
}

func assertPeerDiagnosticFrames(t *testing.T, wire []byte, err error) transport.Request {
	t.Helper()
	assertNoEcho(t, string(wire), err)
	frames := readFixtureFrames(t, wire)
	if len(frames) != 2 {
		t.Fatalf("peer sent %d frames, want init and exactly one diagnostic status", len(frames))
	}
	var init transport.InitMessage
	if !decodeFrame(frames[0], &init) || init.Type != transport.TypeInit || !init.Capabilities[diagnosticCap] {
		t.Error("peer init did not advertise the diagnostic capability")
	}
	var status transport.Request
	diag := fixtureMachineDiagnostic()
	expected, marshalErr := json.Marshal(diag)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if !decodeFrame(frames[1], &status) || status.Type != transport.TypeRequest ||
		status.Component != daemonComponent || status.Method != diagnosticMethod {
		t.Fatalf("peer sent a frame other than diagnostic status, method=%q", status.Method)
	}
	// Compare JSON values, including all member names, independently of field ordering.
	var gotValue, wantValue any
	if json.Unmarshal(status.Params, &gotValue) != nil || json.Unmarshal(expected, &wantValue) != nil ||
		!reflect.DeepEqual(gotValue, wantValue) {
		t.Error("status payload differed from the closed typed diagnostic")
	}
	return status
}

func assertReadinessDiagnostic(t *testing.T, err error) {
	t.Helper()
	requireCode(t, err, wantDiagnosticCode)
	var typed *ReadinessDiagnosticRefusal
	if !errors.As(err, &typed) {
		t.Fatalf("readiness failure did not expose a typed diagnostic: %v", err)
	}
	if got := typed.Diagnostic.Format(); got != fixtureMachineDiagnosticText() {
		t.Errorf("received diagnostic = %q, want %q", got, fixtureMachineDiagnosticText())
	}
	if err.Error() != fixtureMachineDiagnosticText() {
		t.Errorf("operator diagnostic = %q, want %q", err, fixtureMachineDiagnosticText())
	}
	assertNoEcho(t, "", err)
}

// A cancelled readiness channel is a cancellation, not an identity failure: the
// peer returns the context cause and sends no diagnostic status.
func TestReadinessPeerReturnsCancellationNotDiagnostic(t *testing.T) {
	e := readinessEnrollment()
	var in, out bytes.Buffer
	writeFrame(t, &in, transport.InitResponse{
		Type: transport.TypeInitResponse, Name: "weft-fleet", Version: "1",
		Components: []string{daemonComponent}, ProtocolVersion: e.Contract,
	})
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("channel closed by coordinator")
	probe := func(ctx context.Context) (public.ProcessHostIdentity, error) {
		cancel(cause)
		return public.ProcessHostIdentity{}, context.Cause(ctx)
	}
	err := RunReadinessPeer(ctx, &in, &out, e.Contract, fixtureRegistration(e), probe, func(PeerSession) error {
		t.Error("cancelled readiness reached the ready callback")
		return nil
	})
	if !errors.Is(err, cause) {
		t.Fatalf("error = %v, want the context cause", err)
	}
	if frames := readFixtureFrames(t, out.Bytes()); len(frames) != 1 {
		t.Fatalf("peer sent %d frames after cancellation, want only init", len(frames))
	}
}
