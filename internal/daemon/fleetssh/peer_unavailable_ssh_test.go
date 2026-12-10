//go:build darwin || linux

package fleetssh

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

// TestRealSSHMissingPeerIsTyped pins the refusal an operator sees when sshd
// accepts the enrolled key but the forced launcher cannot start a peer: a
// typed, actionable FLEET_PEER_UNAVAILABLE, never a generic SSH or EOF error.
func TestRealSSHMissingPeerIsTyped(t *testing.T) {
	for _, tc := range []struct {
		name, launcher string
		status         int
	}{
		// The shell's status for a missing command differs by platform.
		{"missing_peer_binary", "exec " + shellQuote("/nonexistent/weft") + " worker ssh-peer\n", -1},
		{"launcher_exits_cleanly", "exit 0\n", 0},
		{"peer_crashes_before_init", "printf 'peer crashed\\n' >&2\nexit 1\n", 1},
		{"launcher_fails", "printf 'launcher refused\\n' >&2\nexit 3\n", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startSSHD(t)
			writeFixtureFile(t, f.dir, "launch", "#!/bin/sh\n"+tc.launcher, 0o700)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			inner := &readinessSpy{}
			result, err := ProbeReadiness(ctx, f.config, readinessEnrollment(), inner)
			requireCode(t, err, "FLEET_PEER_UNAVAILABLE")
			inner.assertUnused(t)
			if result != (ReadinessResult{}) {
				t.Errorf("missing peer produced readiness: %+v", result)
			}
			if msg := err.Error(); !strings.Contains(msg, "(weft worker ssh-peer) is missing or exited before init") ||
				strings.Contains(msg, "launcher refused") || strings.Contains(msg, "crashed") ||
				strings.Contains(msg, filepath.Base(f.dir)) {
				t.Errorf("refusal %q must name the missing or exited peer and relay no remote output", msg)
			}
			var public *transport.ProtocolError
			if !errors.As(err, &public) || len(public.Details) != 1 {
				t.Fatalf("refusal %v carries details other than the remote exit status", err)
			}
			status, ok := public.Details["remote_exit_status"].(int)
			if !ok || tc.status >= 0 && status != tc.status || tc.status < 0 && (status == 0 || status == 255) {
				t.Errorf("remote_exit_status = %v, want %d", public.Details["remote_exit_status"], tc.status)
			}
		})
	}
}

// An OpenSSH failure before authentication (exit 255) is not a missing peer.
func TestRealSSHUnreachableHostIsNotPeerUnavailable(t *testing.T) {
	f := startSSHD(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.config
	cfg.Port = listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.KnownHostsFile = writeFixtureFile(t, f.dir, "closed-port-pin",
		strings.Replace(string(readReadinessFile(t, f, filepath.Base(f.config.KnownHostsFile))),
			"]:"+strconv.Itoa(f.port)+" ", "]:"+strconv.Itoa(cfg.Port)+" ", 1), 0o600)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	_, err = ProbeReadiness(ctx, cfg, readinessEnrollment(), &readinessSpy{})
	requireCode(t, err, "FLEET_SSH_FAILED")
}
