package cli

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

const fleetPublicKeyMaxBytes = 16 << 10

var (
	errFleetHostKey = &transport.ProtocolError{
		Code: "FLEET_HOST_PIN_MISSING", Message: "supply verified OpenSSH host public key files",
	}
	errFleetIdentity = &transport.ProtocolError{
		Code: "FLEET_CLIENT_KEY_REJECTED", Message: "supply a readable owner-private OpenSSH identity for offline setup",
	}
)

func provisionFleetSSH(ctx context.Context, proposal fleetProposal) (fleetSSHSetup, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pins, err := verifiedFleetHostPins(ctx, proposal)
	if err != nil {
		return fleetSSHSetup{}, err
	}
	key, err := fleetClientPublicKey(ctx, proposal.IdentityFile)
	if err != nil {
		return fleetSSHSetup{}, err
	}
	return fleetSSHSetup{
		Version: fleetOutputVersion, KnownHosts: pins.knownHosts,
		AuthorizedKeys: fmt.Sprintf(`restrict,command="%s" %s`, proposal.LauncherPath, key),
	}, nil
}

// fleetHostPins are the operator-verified host keys of one proposal, as
// exact known_hosts entries and their SHA256 fingerprints.
type fleetHostPins struct {
	knownHosts, fingerprints []string
}

func verifiedFleetHostPins(ctx context.Context, proposal fleetProposal) (fleetHostPins, error) {
	host := proposal.endpoint().KnownHostsName()
	pins := fleetHostPins{
		knownHosts:   make([]string, 0, len(proposal.HostPublicKeyFiles)),
		fingerprints: make([]string, 0, len(proposal.HostPublicKeyFiles)),
	}
	for _, path := range proposal.HostPublicKeyFiles {
		raw, err := readFleetFile(path, fleetPublicKeyMaxBytes)
		if err != nil {
			return fleetHostPins{}, errFleetHostKey
		}
		key, ok := fleetPublicKey(string(raw))
		if !ok {
			return fleetHostPins{}, errFleetHostKey
		}
		check := fleetKeygen(ctx, "-l", "-f", "-")
		check.Stdin = strings.NewReader(key + "\n")
		if err := check.Run(); err != nil {
			return fleetHostPins{}, errFleetHostKey
		}
		pins.knownHosts = append(pins.knownHosts, host+" "+key)
		pins.fingerprints = append(pins.fingerprints, fleetKeyFingerprint(key))
	}
	return pins, nil
}

// fleetKeyFingerprint renders OpenSSH's SHA256 fingerprint of a canonical
// "algorithm blob" public key returned by fleetPublicKey.
func fleetKeyFingerprint(key string) string {
	_, encoded, _ := strings.Cut(key, " ")
	blob, _ := base64.StdEncoding.DecodeString(encoded)
	digest := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:])
}

func fleetClientPublicKey(ctx context.Context, path string) (string, error) {
	physical, err := filepath.EvalSymlinks(path)
	if err != nil || physical != path {
		return "", errFleetIdentity
	}
	file, err := openFleetFile(path, true)
	if err != nil {
		return "", errFleetIdentity
	}
	defer func() { _ = file.Close() }()
	if _, err := os.Lstat(path + "-cert.pub"); !errors.Is(err, os.ErrNotExist) {
		return "", errFleetIdentity
	}
	// ssh-keygen reads the verified identity descriptor and returns only its
	// public half. Do not read the private bytes into Weft, use a .pub sidecar
	// as authority, prompt for a passphrase, or relay tool stderr.
	cmd := fleetKeygen(ctx, "-y", "-P", "", "-f", "/dev/fd/3")
	cmd.ExtraFiles = []*os.File{file}
	raw, err := cmd.Output()
	if err != nil || len(raw) > fleetPublicKeyMaxBytes {
		return "", errFleetIdentity
	}
	key, ok := fleetPublicKey(string(raw))
	if !ok {
		return "", errFleetIdentity
	}
	return key, nil
}

func fleetKeygen(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh-keygen", args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	return cmd
}

func fleetPublicKey(output string) (string, bool) {
	line := strings.TrimSpace(output)
	fields := strings.Fields(line)
	if len(fields) < 2 || strings.ContainsAny(line, "\r\n") {
		return "", false
	}
	switch fields[0] {
	case "ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
		"sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com":
	default:
		return "", false
	}
	// Relay only the key algorithm and canonical public blob. Comments are
	// operator-controlled and may contain private annotations.
	blob, err := base64.StdEncoding.Strict().DecodeString(fields[1])
	if err != nil || len(blob) == 0 {
		return "", false
	}
	return fields[0] + " " + base64.StdEncoding.EncodeToString(blob), true
}
