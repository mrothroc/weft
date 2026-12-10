package cli

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"wefthq.dev/weft/internal/daemon/fleetssh"
	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

const fleetConfigMaxBytes = 256 << 10

type fleetConfig struct {
	ProjectRoot string                   `json:"project_root"`
	Workers     map[string]fleetProposal `json:"workers"`
}

type fleetProposal struct {
	// EnrollmentID is the stable identity the worker host's ssh-peer profile
	// presents. It survives rotation and re-enrollment.
	EnrollmentID       string   `json:"enrollment_id"`
	Host               string   `json:"host"`
	Port               int      `json:"port"`
	Login              string   `json:"login"`
	HostPublicKeyFiles []string `json:"host_public_key_files"`
	IdentityFile       string   `json:"identity_file"`
	LauncherPath       string   `json:"launcher_path"`
	LauncherProfile    string   `json:"launcher_profile"`
	Capacity           int      `json:"capacity"`
	Engines            []string `json:"engines"`
	NativeScopeID      string   `json:"native_scope_id"`
	ExpectedBuild      string   `json:"expected_build"`
	ExpectedContract   string   `json:"expected_contract"`
}

func loadFleetConfig(path string) (fleetConfig, error) {
	var cfg fleetConfig
	if path == "" {
		return cfg, errFleetConfig
	}
	physical, err := pathutil.Resolve(path)
	if err != nil || !fleetConfigOutsideCheckout(physical) {
		return cfg, errFleetConfig
	}
	raw, err := readFleetFile(physical, fleetConfigMaxBytes)
	if err != nil {
		return cfg, errFleetConfig
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return fleetConfig{}, errFleetConfig
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return fleetConfig{}, errFleetConfig
	}
	root, err := filepath.EvalSymlinks(cfg.ProjectRoot)
	if err != nil || !filepath.IsAbs(root) || root != cfg.ProjectRoot ||
		pathutil.Within(root, physical) || cfg.Workers == nil {
		return fleetConfig{}, errFleetConfig
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return fleetConfig{}, errFleetConfig
	}
	for workerID, proposal := range cfg.Workers {
		if runtimeregistry.ValidateWorkerID(workerID) != nil || !proposal.valid() {
			return fleetConfig{}, errFleetConfig
		}
	}
	return cfg, nil
}

func fleetConfigOutsideCheckout(path string) bool {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		// A linked worktree has a .git file. Lstat also refuses a symlink
		// marker or an ancestor whose checkout status cannot be read.
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, os.ErrNotExist) {
			return false
		}
		if filepath.Dir(dir) == dir {
			return true
		}
	}
}

func (p fleetProposal) endpoint() fleetssh.SSHConfig {
	return fleetssh.SSHConfig{Host: p.Host, Port: p.Port, User: p.Login, IdentityFile: p.IdentityFile}
}

func (p fleetProposal) valid() bool {
	if p.Port == 0 || !p.endpoint().ValidDestination() || p.Capacity < 1 || len(p.Engines) == 0 ||
		len(p.HostPublicKeyFiles) == 0 || len(p.HostPublicKeyFiles) > 32 ||
		!validFleetPath(p.IdentityFile) || !validFleetLauncher(p.LauncherPath) ||
		runtimeregistry.ValidateWorkerID(p.EnrollmentID) != nil {
		return false
	}
	scope, err := hex.DecodeString(p.NativeScopeID)
	if err != nil || len(scope) != 32 || p.NativeScopeID != strings.ToLower(p.NativeScopeID) {
		return false
	}
	for _, value := range []string{p.LauncherProfile, p.ExpectedBuild, p.ExpectedContract} {
		if !validFleetText(value) {
			return false
		}
	}
	for _, engine := range p.Engines {
		if !validFleetText(engine) {
			return false
		}
	}
	for _, pin := range p.HostPublicKeyFiles {
		if !validFleetPath(pin) {
			return false
		}
	}
	return true
}

func validFleetText(value string) bool {
	return strings.TrimSpace(value) != "" && strings.IndexFunc(value, unicode.IsControl) == -1
}

func validFleetPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && validFleetText(path)
}

func validFleetLauncher(path string) bool {
	// The launcher is a single fixed command interpreted by the remote login
	// shell. Limit it to unquoted path characters in both parsers.
	return validFleetPath(path) && path != "/" && strings.IndexFunc(path, func(r rune) bool {
		allowed := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("/._-", r)
		return !allowed
	}) == -1
}

func readFleetFile(path string, limit int64) ([]byte, error) {
	file, err := openFleetFile(path, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errFleetConfig
	}
	return data, nil
}
