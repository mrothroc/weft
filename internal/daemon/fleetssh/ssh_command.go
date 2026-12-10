package fleetssh

import (
	"bufio"
	"context"
	"encoding/base64"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func sshCommand(ctx context.Context, cfg SSHConfig) (*exec.Cmd, error) {
	args, err := sshOptions(cfg)
	if err != nil {
		return nil, err
	}
	args = append(args, "-p", strconv.Itoa(cfg.port()), "-l", cfg.User, "--", cfg.Host)
	cmd := exec.CommandContext(ctx, cfg.executable(), args...)
	cmd.Env = controlledEnv()
	return cmd, nil
}

func sshOptions(cfg SSHConfig) ([]string, error) {
	if !safeSSHPath(cfg.executable()) || !safeSSHPath(cfg.ConfigFile) ||
		!safeSSHPath(cfg.IdentityFile) || !cfg.ValidDestination() ||
		!inertConfig(cfg.ConfigFile) {
		return nil, refusalCode(codeSSHConfig)
	}
	if !safeSSHPath(cfg.KnownHostsFile) || !hasHostPin(cfg) {
		return nil, refusalCode(codeHostPinMissing)
	}
	knownHosts := cfg.KnownHostsFile
	if strings.ContainsAny(knownHosts, " \t") {
		knownHosts = "\"" + knownHosts + "\""
	}
	return []string{
		"-F", cfg.ConfigFile, "-T", "-i", cfg.IdentityFile,
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + knownHosts,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "KnownHostsCommand=none",
		"-o", "VerifyHostKeyDNS=no",
		"-o", "CheckHostIP=no",
		"-o", "UpdateHostKeys=no",
		"-o", "CanonicalizeHostname=no",
		"-o", "IdentitiesOnly=yes",
		"-o", "IdentityAgent=none",
		"-o", "BatchMode=yes",
		"-o", "PreferredAuthentications=publickey",
		"-o", "PubkeyAuthentication=yes",
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "GSSAPIAuthentication=no",
		"-o", "HostbasedAuthentication=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPersist=no",
		"-o", "ControlPath=none",
		"-o", "ProxyCommand=none",
		"-o", "ProxyJump=none",
		"-o", "ClearAllForwardings=yes",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "PermitLocalCommand=no",
		"-o", "PermitRemoteOpen=none",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=10",
		"-o", "ServerAliveCountMax=3",
	}, nil
}

func (cfg SSHConfig) executable() string {
	if cfg.Executable == "" {
		return "/usr/bin/ssh"
	}
	return cfg.Executable
}

func (cfg SSHConfig) port() int {
	if cfg.Port == 0 {
		return 22
	}
	return cfg.Port
}

func controlledEnv() []string {
	return []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
}

// ValidDestination checks a proposed endpoint against the SSH launcher rules.
func (cfg SSHConfig) ValidDestination() bool {
	port := cfg.port()
	return port > 0 && port <= 65535 && safeSSHName(cfg.User) &&
		(net.ParseIP(cfg.Host) != nil || safeSSHName(cfg.Host))
}

func safeSSHName(s string) bool {
	return s != "" && !strings.HasPrefix(s, "-") && strings.IndexFunc(s, func(r rune) bool {
		return !asciiAlphanumeric(r) && !strings.ContainsRune("._-", r)
	}) == -1
}

func asciiAlphanumeric(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func safeSSHPath(path string) bool {
	return filepath.IsAbs(path) && !strings.ContainsAny(path, "\x00\r\n\"\\$%")
}

// A comments-only file is sufficient to bypass both implicit OpenSSH config
// layers. It cannot add SendEnv, additional identities, or other directives.
func inertConfig(path string) bool {
	return scanSSHFile(path, func(scan *bufio.Scanner) bool {
		for scan.Scan() {
			line := strings.TrimSpace(scan.Text())
			if line != "" && !strings.HasPrefix(line, "#") {
				return false
			}
		}
		return scan.Err() == nil
	})
}

// KnownHostsName returns the exact OpenSSH name for this endpoint.
func (cfg SSHConfig) KnownHostsName() string {
	host := strings.ToLower(cfg.Host)
	if cfg.port() != 22 {
		return "[" + host + "]:" + strconv.Itoa(cfg.port())
	}
	return host
}

func hasHostPin(cfg SSHConfig) bool {
	host := cfg.KnownHostsName()
	return scanSSHFile(cfg.KnownHostsFile, func(scan *bufio.Scanner) bool {
		found := false
		for scan.Scan() {
			fields := strings.Fields(scan.Text())
			if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
				continue
			}
			// A wildcard or CA entry could otherwise authorize a different
			// key even while an exact pin is present.
			if len(fields) < 3 || strings.ContainsAny(fields[0], "@*!?|") {
				return false
			}
			for name := range strings.SplitSeq(fields[0], ",") {
				if strings.EqualFold(name, host) {
					key, err := base64.StdEncoding.DecodeString(fields[2])
					found = found || (err == nil && len(key) != 0)
				}
			}
		}
		return scan.Err() == nil && found
	})
}

func scanSSHFile(path string, read func(*bufio.Scanner) bool) bool {
	const maxSSHFileSize = 1 << 20
	// Check the file type before opening, so an invalid FIFO cannot block.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxSSHFileSize {
		return false
	}
	file, err := os.Open(path) // #nosec G703 -- operator-selected absolute SSH configuration path.
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	return read(bufio.NewScanner(file))
}
