//go:build darwin || linux

package fleetssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/fleetssh/fleetsshtest"
)

const fixturePublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestSSHMissingHostPin(t *testing.T) {
	dir := t.TempDir()
	cfg := SSHConfig{
		Executable: "/usr/bin/ssh", Host: "127.0.0.1", Port: 49152, User: "fixture",
		ConfigFile:     writeFixtureFile(t, dir, "ssh_config", "", 0o600),
		IdentityFile:   writeFixtureFile(t, dir, "id", "", 0o600),
		KnownHostsFile: writeFixtureFile(t, dir, "known_hosts", "", 0o600),
	}
	for _, tc := range []struct{ name, pinFile string }{
		{"absent-file", filepath.Join(dir, "no-known-hosts")},
		{"empty-file", cfg.KnownHostsFile},
		{"unrelated-host", writeFixtureFile(t, dir, "unrelated-host", "[127.0.0.1]:49153 "+fixturePublicKey+"\n", 0o600)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cfg
			cfg.KnownHostsFile = tc.pinFile
			a := &fixtureAuthority{}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			requireCode(t, ServeSSH(ctx, cfg, fixtureEnrollment(), a), "FLEET_HOST_PIN_MISSING")
			if len(a.registrations) != 0 || a.calls != 0 {
				t.Fatal("SSH without an endpoint pin reached authority")
			}
		})
	}
}

func TestSSHClientCommandIsolation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WEFT_WORKER_CREDENTIAL", redactionCanary)
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(dir, "unselected-agent"))
	cfg := SSHConfig{
		Executable: "/usr/bin/ssh", Host: "127.0.0.1", Port: 49152, User: "fixture",
		ConfigFile:     writeFixtureFile(t, dir, "ssh_config", "", 0o600),
		KnownHostsFile: writeFixtureFile(t, dir, "known_hosts", "[127.0.0.1]:49152 "+fixturePublicKey+"\n", 0o600),
		IdentityFile:   writeFixtureFile(t, dir, "id", "", 0o600),
	}
	cmd, err := sshCommand(t.Context(), cfg)
	if err != nil {
		t.Fatalf("build controlled SSH command: %v", err)
	}
	if cmd.Path != cfg.Executable || !slices.Contains(cmd.Args, cfg.IdentityFile) || !hasSSHOption(cmd.Args, "-F", cfg.ConfigFile) ||
		!slices.Contains(cmd.Environ(), "LC_ALL=C") || strings.Contains(strings.Join(append(slices.Clone(cmd.Args), cmd.Environ()...), "\n"), redactionCanary) {
		t.Fatal("SSH command did not use controlled config, identity and locale or leaked a credential")
	}
	args := append([]string{"-G"}, cmd.Args[1:]...)
	effective := exec.CommandContext(t.Context(), cmd.Path, args...)
	effective.Env, effective.Dir = cmd.Env, cmd.Dir
	output, err := effective.Output()
	if err != nil {
		t.Fatalf("inspect controlled SSH config using ssh -G: %v", err)
	}
	got := map[string][]string{}
	for _, line := range strings.Split(string(output), "\n") {
		key, value, _ := strings.Cut(line, " ")
		got[key] = append(got[key], value)
	}
	for key, want := range map[string]string{
		"hostname": cfg.Host, "user": cfg.User, "port": strconv.Itoa(cfg.Port),
		"stricthostkeychecking": "true", "userknownhostsfile": cfg.KnownHostsFile,
		"globalknownhostsfile": "/dev/null", "identityfile": cfg.IdentityFile,
		"identitiesonly": "yes", "batchmode": "yes", "preferredauthentications": "publickey",
		"passwordauthentication": "no", "kbdinteractiveauthentication": "no",
		"controlmaster": "false", "controlpersist": "no", "requesttty": "false", "clearallforwardings": "yes",
		"identityagent": "none", "verifyhostkeydns": "false",
		"forwardagent": "no", "forwardx11": "no", "permitlocalcommand": "no",
	} {
		// OpenSSH versions render booleans as either yes/no or true/false.
		if len(got[key]) != 1 || normalizeSSHBool(got[key][0]) != normalizeSSHBool(want) {
			t.Errorf("effective SSH %s = %q, want %q", key, got[key], want)
		}
	}
	for _, key := range []string{"proxycommand", "proxyjump", "controlpath", "localforward", "remoteforward", "dynamicforward", "sendenv", "knownhostscommand"} {
		if values := got[key]; len(values) != 0 && !slices.Equal(values, []string{"none"}) {
			t.Errorf("effective SSH unexpectedly has %s = %q", key, values)
		}
	}
}

func hasSSHOption(args []string, option, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == option && args[i+1] == value {
			return true
		}
	}
	return false
}

func normalizeSSHBool(s string) string {
	switch s {
	case "yes":
		return "true"
	case "no":
		return "false"
	default:
		return s
	}
}

func TestRealSSHSessionAndNoListeners(t *testing.T) {
	f := startSSHD(t)
	var observationErr error
	observation := func() error {
		raw, err := os.ReadFile(filepath.Join(f.dir, "peer.pid"))
		if err != nil {
			return fmt.Errorf("observe active forced-command peer: %w", err)
		}
		peerPID, err := strconv.Atoi(string(raw))
		if err != nil || peerPID <= 0 || peerPID == os.Getpid() || peerPID == f.pid {
			return fmt.Errorf("invalid forced-command peer PID")
		}
		return checkListenerOwnership(f.pid, f.port, os.Getpid(), peerPID)
	}
	a := &fixtureAuthority{onRequest: func() error {
		observationErr = observation()
		return observationErr
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	err := ServeSSH(ctx, f.config, fixtureEnrollment(), a)
	if observationErr != nil {
		t.Fatal(observationErr)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("authenticated SSH session did not reach ready and complete its fixture request: %v", err)
	}
	if len(a.registrations) != 1 || a.calls != 1 || len(a.bindings) != 1 || len(a.disconnected) != 1 {
		t.Fatalf("expected one registered, ready and disconnected session, registrations=%d requests=%d disconnects=%d", len(a.registrations), a.calls, len(a.disconnected))
	}
	if _, err := os.Stat(filepath.Join(f.dir, "peer-received-reply")); err != nil {
		t.Fatalf("forced-command peer did not observe a successful fixture reply: %v", err)
	}
	if a.bindings[0].Instance != "authority-session-1" || a.disconnected[0] != a.bindings[0] {
		t.Fatal("SSH session did not bind its poll and disconnect to the session issued by authority")
	}
}

func TestRealSSHRefusesUntrustedKeys(t *testing.T) {
	f := startSSHD(t)
	wrongHost := makeSSHKey(t, f.keygen, f.dir, "different-host")
	wrongClient := makeSSHKey(t, f.keygen, f.dir, "different-client")
	wrongPin := f.writePin(t, "wrong-pin", wrongHost)
	for _, tc := range []struct{ name, key, pin, code string }{
		{"changed-host-pin", f.config.IdentityFile, wrongPin, "FLEET_HOST_PIN_MISMATCH"},
		{"invalid-client-key", wrongClient, f.config.KnownHostsFile, "FLEET_CLIENT_KEY_REJECTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := f.config
			cfg.IdentityFile, cfg.KnownHostsFile = tc.key, tc.pin
			a := &fixtureAuthority{}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			requireCode(t, ServeSSH(ctx, cfg, fixtureEnrollment(), a), tc.code)
			if len(a.registrations) != 0 || a.calls != 0 {
				t.Fatal("untrusted SSH channel reached authority")
			}
			if _, err := os.Stat(filepath.Join(f.dir, "peer-started")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("untrusted key started the peer or the start check failed: %v", err)
			}
		})
	}
}

type sshdFixture struct {
	dir, keygen string
	config      SSHConfig
	pid, port   int
}

func startSSHD(t *testing.T) sshdFixture {
	t.Helper()
	f := fleetsshtest.Start(t)
	return sshdFixture{dir: f.Dir, keygen: f.Keygen, pid: f.PID, port: f.Port, config: SSHConfig{
		Executable: f.SSH, Host: f.Host, Port: f.Port, User: f.User,
		ConfigFile: f.ConfigFile, KnownHostsFile: f.KnownHostsFile, IdentityFile: f.ClientKey,
	}}
}

func makeSSHKey(t *testing.T, keygen, dir, name string) string {
	t.Helper()
	return fleetsshtest.MakeKey(t, keygen, dir, name)
}

func (f sshdFixture) writePin(t *testing.T, name, key string) string {
	t.Helper()
	return fleetsshtest.SSHD{Dir: f.dir, Port: f.port}.WritePin(t, name, key)
}

func readFixturePublicKey(t *testing.T, key string) string {
	t.Helper()
	return fleetsshtest.PublicKey(t, key)
}

func writeFixtureFile(t *testing.T, dir, name, content string, perm os.FileMode) string {
	t.Helper()
	return fleetsshtest.WriteFile(t, dir, name, content, perm)
}

func shellQuote(s string) string { return fleetsshtest.ShellQuote(s) }
