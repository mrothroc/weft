package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// errNativeHostDiagnostic has the shape of procidentity's ordered three-source
// refusal: every source path with its reason, in probe order.
var errNativeHostDiagnostic = errors.New("native process host source unavailable: " +
	"/etc/machine-id: open /etc/machine-id: no such file or directory; " +
	"/var/lib/dbus/machine-id: open /var/lib/dbus/machine-id: permission denied; " +
	"/etc/weft/host-id: owner UID 0, want 501")

var nativeHostDiagnosticParts = []string{
	"native process host source unavailable",
	"/etc/machine-id: open /etc/machine-id: no such file or directory",
	"/var/lib/dbus/machine-id: open /var/lib/dbus/machine-id: permission denied",
	"/etc/weft/host-id: owner UID 0, want 501",
}

func assertNativeHostDiagnostic(t *testing.T, where, got string) {
	t.Helper()
	for _, part := range nativeHostDiagnosticParts {
		if !strings.Contains(got, part) {
			t.Errorf("%s lost %q: %s", where, part, got)
		}
	}
}

// TestLeaseBoundarySurfacesNativeHostDiagnostic pins the lease and saved
// binding boundary: a local procidentity capture failure keeps its typed kind
// and code, and its ordered diagnostic reaches the operator verbatim.
func TestLeaseBoundarySurfacesNativeHostDiagnostic(t *testing.T) {
	backend := &pluginWorkerBackend{router: processRecoveryFixtureRouter(t)}
	withProcessRecoveryIdentity(t, func(context.Context) (public.ProcessHostIdentity, error) {
		return public.ProcessHostIdentity{}, errNativeHostDiagnostic
	})
	_, err := backend.requiredProcessHost(t.Context())
	if err == nil {
		t.Fatal("capture failure was accepted")
	}
	var protocol interface{ ErrorKind() string }
	if !errors.As(err, &protocol) || protocol.ErrorKind() != public.ErrorKindProcessRecoveryOriginCaptureFailed {
		t.Fatalf("classification changed: %T %v", err, err)
	}
	if !strings.Contains(err.Error(), "native process origin unavailable") {
		t.Errorf("lost the boundary summary: %v", err)
	}
	assertNativeHostDiagnostic(t, "lease boundary", err.Error())
}

// TestRecoverHoldSurfacesNativeHostDiagnostic pins the recovery boundary: the
// local capture failure keeps exit 5 and its code, and both the text error and
// the JSON error.message carry the ordered diagnostic verbatim.
func TestRecoverHoldSurfacesNativeHostDiagnostic(t *testing.T) {
	f := newRecoveryCLIFixture(t)
	ports := f.ports()
	ports.Identity = func(context.Context) (public.ProcessHostIdentity, error) {
		return public.ProcessHostIdentity{}, errNativeHostDiagnostic
	}
	out, _, err := runRecoveryFixture(t, ports, "1")
	if recoveryExit(err) != 5 {
		t.Fatalf("exit = %d, want 5: %v", recoveryExit(err), err)
	}
	assertNativeHostDiagnostic(t, "text error", err.Error())
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if jsonErr := json.Unmarshal([]byte(out), &body); jsonErr != nil {
		t.Fatalf("decode %q: %v", out, jsonErr)
	}
	if body.Error.Code != public.ErrorKindProcessRecoveryOriginCaptureFailed {
		t.Fatalf("code = %q", body.Error.Code)
	}
	if !strings.Contains(body.Error.Message, "native engine host identity unavailable") {
		t.Errorf("lost the boundary summary: %q", body.Error.Message)
	}
	assertNativeHostDiagnostic(t, "JSON error.message", body.Error.Message)
}

// TestRecoverHoldKeepsGenericMessageForMalformedIdentity keeps the safe
// generic mapping when the identity was read but is malformed: no reason text
// is invented or echoed.
func TestRecoverHoldKeepsGenericMessageForMalformedIdentity(t *testing.T) {
	f := newRecoveryCLIFixture(t)
	ports := f.ports()
	ports.Identity = func(context.Context) (public.ProcessHostIdentity, error) {
		return public.ProcessHostIdentity{ScopeID: "not-hex"}, nil
	}
	out, _, err := runRecoveryFixture(t, ports, "1")
	if recoveryExit(err) != 5 {
		t.Fatalf("exit = %d, want 5: %v", recoveryExit(err), err)
	}
	if !strings.Contains(out, `"message":"native engine host identity unavailable"`) || strings.Contains(out, "not-hex") {
		t.Fatalf("malformed identity changed the generic message: %s", out)
	}
}
