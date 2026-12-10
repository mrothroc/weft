//go:build darwin || linux

package fleetssh

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestRealSSHReadinessProvesSuccessorWithoutLease(t *testing.T) {
	f := startReadinessSSHD(t, "lease")
	successor := makeSSHKey(t, f.keygen, f.dir, "successor-client")
	authorized := readReadinessFile(t, f, "authorized_keys")
	currentPublicKey := readFixturePublicKey(t, f.config.IdentityFile)
	if bytes.Count(authorized, []byte(currentPublicKey)) != 1 {
		t.Fatal("fixture lacks the original authorized key")
	}
	successorLine := bytes.Replace(authorized, []byte(currentPublicKey), []byte(readFixturePublicKey(t, successor)), 1)
	writeFixtureFile(t, f.dir, "authorized_keys", string(authorized)+string(successorLine), 0o600)
	f.config.IdentityFile = successor

	e := readinessEnrollment()
	inner := &readinessSpy{activeKey: "current-client", existingHold: "hold-on-original-scope"}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	got, err := ProbeReadiness(ctx, f.config, e, inner)
	inner.assertUnused(t)
	if got != (ReadinessResult{ScopeID: fixtureScope, Build: e.Build}) || err != nil {
		t.Errorf("matching authenticated registration did not prove readiness: %+v, %v", got, err)
	}
	if inner.activeKey != "current-client" || inner.existingHold != "hold-on-original-scope" {
		t.Error("successor proof changed the active selector or existing hold")
	}

	wire := readReadinessFile(t, f, "readiness-in")
	frames := readFixtureFrames(t, wire)
	if len(frames) != 3 {
		t.Fatalf("want init response, registration proof and lease refusal, got %d frames", len(frames))
	}
	var reply transport.Response
	if !decodeFrame(frames[2], &reply) || reply.Type != transport.TypeResponse || reply.RequestID != peerRequestIDs(t, f)[1] ||
		reply.Error == nil || len(reply.Result) != 0 {
		t.Fatal("authenticated lease request did not receive a correlated refusal without a grant")
	}
	requireCode(t, reply.Error, wantReadOnlyCode)
	assertReadinessContainsNoPrivateKey(t, f, successor, wire, err)
}

func TestRealSSHReadinessRejectsUntrustedKeys(t *testing.T) {
	f := startReadinessSSHD(t, "lease")
	wrongHost := makeSSHKey(t, f.keygen, f.dir, "different-host")
	wrongClient := makeSSHKey(t, f.keygen, f.dir, "different-client")
	wrongPin := f.writePin(t, "wrong-pin", wrongHost)
	for _, tc := range []struct{ name, key, pin, code string }{
		{"changed_host_pin", f.config.IdentityFile, wrongPin, "FLEET_HOST_PIN_MISMATCH"},
		{"wrong_client_key", wrongClient, f.config.KnownHostsFile, "FLEET_CLIENT_KEY_REJECTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := f.config
			cfg.IdentityFile, cfg.KnownHostsFile = tc.key, tc.pin
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			inner := &readinessSpy{}
			result, err := ProbeReadiness(ctx, cfg, readinessEnrollment(), inner)
			requireCode(t, err, tc.code)
			inner.assertUnused(t)
			if result != (ReadinessResult{}) {
				t.Errorf("untrusted key produced readiness: %+v", result)
			}
			if _, err := os.Stat(filepath.Join(f.dir, "peer-started")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("untrusted key started the forced peer or stat failed: %v", err)
			}
		})
	}
}

func TestRealSSHReadinessReportsChangedScope(t *testing.T) {
	f := startReadinessSSHD(t, "changed-scope")
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	inner := &readinessSpy{existingHold: "hold-on-original-scope"}
	result, err := ProbeReadiness(ctx, f.config, readinessEnrollment(), inner)
	inner.assertUnused(t)
	if result != (ReadinessResult{}) || inner.existingHold != "hold-on-original-scope" {
		t.Fatal("changed scope produced readiness or affected the existing hold")
	}
	assertScopeRefusal(t, readReadinessFile(t, f, "readiness-in"), err, peerRequestIDs(t, f)[0])
}

func TestRealSSHReadinessRelaysIdentityDiagnostic(t *testing.T) {
	f := startReadinessSSHD(t, "identity-failure")
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	inner := &readinessSpy{}
	result, err := ProbeReadiness(ctx, f.config, readinessEnrollment(), inner)
	inner.assertUnused(t)
	if result != (ReadinessResult{}) {
		t.Errorf("failed identity yielded readiness: %+v", result)
	}
	wire := readReadinessFile(t, f, "readiness-out")
	status := assertPeerDiagnosticFrames(t, wire, err)
	in := readReadinessFile(t, f, "readiness-in")
	wireErr := refusal(t, in, err, status.RequestID)
	requireCode(t, wireErr, wantDiagnosticCode)
	if strings.Contains(string(in), fixtureMachineDiagnosticText()) {
		t.Error("coordinator sent its rendered native diagnostic back over SSH")
	}
	assertReadinessDiagnostic(t, err)
}

// peerRequestIDs returns the ids of the requests the real peer sent, in order.
// Each is a fresh UUID minted for that invocation, never a per-connection
// counter that would repeat after a reconnect.
func peerRequestIDs(t *testing.T, f sshdFixture) []string {
	t.Helper()
	var ids []string
	seen := map[string]bool{}
	for _, frame := range readFixtureFrames(t, readReadinessFile(t, f, "readiness-out")) {
		var req transport.Request
		if !decodeFrame(frame, &req) || req.Type != transport.TypeRequest {
			continue
		}
		if _, err := uuid.Parse(req.RequestID); err != nil || seen[req.RequestID] {
			t.Fatalf("peer request id %q is not a fresh UUID", req.RequestID)
		}
		seen[req.RequestID] = true
		ids = append(ids, req.RequestID)
	}
	if len(ids) == 0 {
		t.Fatal("peer sent no requests")
	}
	return ids
}

func startReadinessSSHD(t *testing.T, scenario string) sshdFixture {
	t.Helper()
	f := startSSHD(t)
	writeFixtureFile(t, f.dir, "readiness-scenario", scenario, 0o600)
	return f
}

func readReadinessFile(t *testing.T, f sshdFixture, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertReadinessContainsNoPrivateKey(t *testing.T, f sshdFixture, path string, inbound []byte, err error) {
	t.Helper()
	outbound := readReadinessFile(t, f, "readiness-out")
	private, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, segment := range strings.Fields(string(private)) {
		// Include encoded payload lines, each of which is substantial.
		if len(segment) > 40 && (bytes.Contains(inbound, []byte(segment)) || bytes.Contains(outbound, []byte(segment)) ||
			(err != nil && strings.Contains(err.Error(), segment))) {
			t.Fatal("readiness leaked private key bytes")
		}
	}
}
