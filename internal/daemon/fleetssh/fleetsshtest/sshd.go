//go:build darwin || linux

package fleetsshtest

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// SSHD is a running fixture server. The client fields name a pinned,
// inert configuration that authenticates with ClientKey.
type SSHD struct {
	Dir, Keygen, SSH                       string
	Host, User, ConfigFile, KnownHostsFile string
	ClientKey, HostKey                     string
	PID, Port                              int
}

// Start runs sshd until the test ends and returns once a pinned key has
// authenticated. The forced command becomes the test peer afterwards.
func Start(t *testing.T) SSHD {
	t.Helper()
	if os.Getuid() == 0 {
		Unavailable(t, "fixture requires an unprivileged same-UID login")
	}
	sshd := executable(t, "sshd", "/usr/sbin/sshd")
	ssh := executable(t, "ssh", "/usr/bin/ssh")
	keygen := executable(t, "ssh-keygen", "/usr/bin/ssh-keygen")
	// The account database is banned repo-wide (tools/lint-home-resolution);
	// the same-UID login comes from the environment.
	loginName := os.Getenv("USER")
	if loginName == "" {
		loginName = os.Getenv("LOGNAME")
	}
	if loginName == "" {
		t.Fatal("same-UID sshd fixture needs the login name: set USER or LOGNAME")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		Unavailable(t, "cannot bind a high loopback port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	defer func() { _ = listener.Close() }()
	// Resolve the temp directory: fleet key paths must be physical paths.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hostKey := MakeKey(t, keygen, dir, "host")
	clientKey := MakeKey(t, keygen, dir, "client")
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := WriteFile(t, dir, "launch", "#!/bin/sh\n"+
		"if [ ! -f "+ShellQuote(filepath.Join(dir, "peer-active"))+" ]; then printf 'fixture-authenticated\\n'; exit 0; fi\n"+
		": > "+ShellQuote(filepath.Join(dir, "peer-started"))+" || exit 98\n"+
		"cd "+ShellQuote(dir)+" || exit 98\n"+
		"exec /usr/bin/env -i HOME="+ShellQuote(dir)+" PATH=/usr/bin:/bin LC_ALL=C"+
		" GOCACHE="+ShellQuote(os.Getenv("GOCACHE"))+" GOMODCACHE="+ShellQuote(os.Getenv("GOMODCACHE"))+
		" "+PeerDirEnv+"="+ShellQuote(dir)+" "+ShellQuote(testBin)+"\n", 0o700)
	publicKey := PublicKey(t, clientKey)
	authorizedKeys := WriteFile(t, dir, "authorized_keys", fmt.Sprintf("restrict,command=%q %s\n", "exec /bin/sh "+ShellQuote(launcher), publicKey), 0o600)
	cfgFile := WriteFile(t, dir, "sshd_config", fmt.Sprintf(`Port %d
ListenAddress 127.0.0.1
HostKey "%s"
PidFile "%s"
AuthorizedKeysFile "%s"
StrictModes no
UsePAM no
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
AuthenticationMethods publickey
AllowUsers %s
PermitTTY no
DisableForwarding yes
PermitUserRC no
UseDNS no
LogLevel VERBOSE
`, port, hostKey, filepath.Join(dir, "sshd.pid"), authorizedKeys, loginName), 0o600)
	f := SSHD{Dir: dir, Keygen: keygen, SSH: ssh, Port: port, Host: "127.0.0.1", User: loginName,
		ConfigFile: WriteFile(t, dir, "ssh_config", "", 0o600), ClientKey: clientKey, HostKey: hostKey}
	f.KnownHostsFile = f.WritePin(t, "known_hosts", hostKey)

	logPath := filepath.Join(dir, "sshd.stderr")
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	cmd := exec.Command(sshd, "-D", "-e", "-f", cfgFile)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.Stdout, cmd.Stderr = log, log
	cmd.Dir = dir
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		Unavailable(t, "cannot start foreground sshd: %v", err)
	}
	f.PID = cmd.Process.Pid
	exited := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	f.awaitAuthentication(t, exited, func() error { return exitErr }, logPath)
	WriteFile(t, dir, "peer-active", "", 0o600)
	return f
}

func (f SSHD) awaitAuthentication(t *testing.T, exited <-chan struct{}, exitErr func() error, logPath string) {
	t.Helper()
	// This independent probe establishes the fixture before calling any S1 stub.
	// The ignored remote command also verifies that sshd ran the forced command.
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	args := []string{"-F", f.ConfigFile, "-T", "-i", f.ClientKey, "-o", "BatchMode=yes",
		"-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + f.KnownHostsFile,
		"-o", "GlobalKnownHostsFile=/dev/null", "-o", "ConnectTimeout=1", "-p", strconv.Itoa(f.Port),
		"-l", f.User, f.Host, "exit 97"}
	for {
		attempt, stop := context.WithTimeout(ctx, 2*time.Second)
		cmd := exec.CommandContext(attempt, f.SSH, args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + f.Dir}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		stop()
		if err == nil {
			if string(out) != "fixture-authenticated\n" {
				t.Fatal("authenticated readiness did not run the configured forced command")
			}
			return
		}
		select {
		case <-exited:
			data, _ := os.ReadFile(logPath)
			Unavailable(t, "foreground sshd exited before authentication (%v): %s", exitErr(), strings.TrimSpace(string(data)))
		case <-ctx.Done():
			data, _ := os.ReadFile(logPath)
			Unavailable(t, "same-UID pinned authentication failed (%v): client=%q sshd=%q", err, stderr.String(), strings.TrimSpace(string(data)))
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Unavailable fails the test: the real-sshd fixture is required. A host
// that cannot run sshd opts out with WEFT_FLEET_SSHD_SKIP=<reason>, and the
// skip prints that reason beside the observed failure.
func Unavailable(t *testing.T, format string, args ...any) {
	t.Helper()
	skip, message := UnavailableOutcome(os.Getenv("WEFT_FLEET_SSHD_SKIP"), fmt.Sprintf(format, args...))
	if skip {
		t.Skip(message)
	}
	t.Fatal(message)
}

func UnavailableOutcome(skipReason, detail string) (bool, string) {
	message := "real-sshd fixture unavailable: " + detail
	if reason := strings.TrimSpace(skipReason); reason != "" {
		return true, fmt.Sprintf("skipped by WEFT_FLEET_SSHD_SKIP=%q: %s", reason, message)
	}
	return false, message + " (set WEFT_FLEET_SSHD_SKIP=<reason> to skip on a host that cannot run sshd)"
}

func executable(t *testing.T, name, fallback string) string {
	t.Helper()
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	if path, err := exec.LookPath(fallback); err == nil {
		return path
	}
	Unavailable(t, "%s is unavailable on PATH and at %s", name, fallback)
	return ""
}

func MakeKey(t *testing.T, keygen, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, keygen, "-q", "-t", "ed25519", "-N", "", "-f", path).CombinedOutput(); err != nil {
		Unavailable(t, "generate fresh fixture key with ssh-keygen: %v: %s", err, output)
	}
	return path
}

func (f SSHD) WritePin(t *testing.T, name, key string) string {
	t.Helper()
	return WriteFile(t, f.Dir, name, fmt.Sprintf("[127.0.0.1]:%d %s\n", f.Port, PublicKey(t, key)), 0o600)
}

func PublicKey(t *testing.T, key string) string {
	t.Helper()
	publicKey, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(publicKey))
}

func WriteFile(t *testing.T, dir, name, content string, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	// #nosec G703 -- test-owned path under the fixture temp directory.
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	return path
}

func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
