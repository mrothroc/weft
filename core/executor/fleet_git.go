package executor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// FleetGitDescriptor carries the frozen Git inputs for one fleet acquisition.
type FleetGitDescriptor struct {
	RepositoryID     string
	SourceEndpointID string
	SourceRef        string
	BaseOID          string
	ResultEndpointID string
	ResultRef        string
}

// FleetGitConfig is supplied by worker-local configuration.
type FleetGitConfig struct {
	CacheRoot string
	Endpoints map[string]string
	Transfer  FleetGitTransferConfig
}

type FleetGitTransferConfig struct {
	TransferTimeout  time.Duration
	VerifyTimeout    time.Duration
	Attempts         int
	OperationTimeout time.Duration
	RetryBackoff     time.Duration
}

type FleetGitSource struct {
	Repository string
	BaseOID    string
}

type FleetGitPush struct {
	Ref     string
	HeadOID string
	Force   bool
	Delete  bool
}

type FleetGitError struct {
	Code  string
	Phase string
	cause error
}

func (e *FleetGitError) Error() string { return e.Code + ": " + e.Phase }
func (e *FleetGitError) Unwrap() error { return e.cause }

const (
	FleetGitFetchFailed      = "FLEET_GIT_FETCH_FAILED"
	FleetGitBaseUnavailable  = "FLEET_GIT_BASE_UNAVAILABLE"
	FleetGitResultRefRefused = "FLEET_GIT_RESULT_REF_REFUSED"
	FleetGitPushFailed       = "FLEET_GIT_PUSH_FAILED"
	FleetGitVerifyFailed     = "FLEET_GIT_VERIFY_FAILED"
	FleetGitTransferTimeout  = "FLEET_GIT_TRANSFER_TIMEOUT"
	FleetGitPushUnconfirmed  = "FLEET_GIT_PUSH_UNCONFIRMED"
)

type FleetGitAdapter struct {
	config FleetGitConfig
	git    string
}

const fleetGitResultNamespace = "refs/heads/weft/results/"

// DefaultFleetGitTransferConfig is sized for a LAN pilot: two transfer attempts
// leave time for verification and backoff inside one operation cap.
func DefaultFleetGitTransferConfig() FleetGitTransferConfig {
	return FleetGitTransferConfig{
		TransferTimeout: 30 * time.Second, VerifyTimeout: 5 * time.Second,
		Attempts: 2, OperationTimeout: 75 * time.Second, RetryBackoff: time.Second,
	}
}

func NewFleetGitAdapter(config FleetGitConfig) (*FleetGitAdapter, error) {
	if !filepath.IsAbs(config.CacheRoot) || filepath.Clean(config.CacheRoot) != config.CacheRoot ||
		filepath.Dir(config.CacheRoot) == config.CacheRoot {
		return nil, errors.New("fleet Git cache must be a clean absolute directory below the filesystem root")
	}
	if config.Transfer == (FleetGitTransferConfig{}) {
		config.Transfer = DefaultFleetGitTransferConfig()
	}
	timing := config.Transfer
	if timing.Attempts <= 0 || timing.TransferTimeout <= 0 || timing.VerifyTimeout <= 0 ||
		timing.OperationTimeout <= 0 || timing.RetryBackoff < 0 {
		return nil, errors.New("fleet Git requires positive timeout and attempt bounds and nonnegative backoff")
	}
	config.Endpoints = maps.Clone(config.Endpoints)
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("fleet Git executable is unavailable")
	}
	git, err = filepath.Abs(git)
	if err != nil {
		return nil, errors.New("fleet Git executable could not be pinned")
	}
	return &FleetGitAdapter{config: config, git: git}, nil
}

// Validate binds the descriptor to the exact grant and the worker's pinned
// endpoint registry. Diagnostics never include an endpoint value.
func (d FleetGitDescriptor) Validate(run RunBinding, endpoints map[string]string) error {
	if err := d.validateBinding(run); err != nil {
		return err
	}
	if !validFleetGitEndpoint(endpoints[d.SourceEndpointID]) || !validFleetGitEndpoint(endpoints[d.ResultEndpointID]) {
		return errors.New("fleet Git requires pinned SSH or local file endpoints without userinfo, query or fragment")
	}
	return nil
}

func (d FleetGitDescriptor) validateBinding(run RunBinding) error {
	generation, err := strconv.ParseUint(run.Lease.Generation, 10, 64)
	if run.Validate() != nil || run.Placement != "pool" || !fleetGitID(run.RunID) ||
		err != nil || generation == 0 || strconv.FormatUint(generation, 10) != run.Lease.Generation {
		return errors.New("fleet Git requires a canonical pool acquisition")
	}
	if !fleetGitID(d.RepositoryID) || !fleetGitID(d.SourceEndpointID) || !fleetGitID(d.ResultEndpointID) {
		return errors.New("fleet Git requires repository and pinned endpoint identifiers")
	}
	if !validEffectRefName(d.SourceRef) || !fleetGitOID(d.BaseOID) {
		return errors.New("fleet Git requires a full source ref and base commit OID")
	}
	want := fmt.Sprintf("%s%s/attempt-%d-g%d", fleetGitResultNamespace, run.RunID, run.Attempt, generation)
	if d.ResultRef != want || !validEffectRefName(d.ResultRef) {
		return errors.New("fleet Git result ref does not match the acquisition")
	}
	return nil
}

func fleetGitID(s string) bool {
	return effectOperatorRemoteName.MatchString(s) && s[0] != '-' && s[0] != '.' && !strings.Contains(s, "..")
}

func fleetGitOID(s string) bool {
	return validResultObjectID(s) && strings.Trim(s, "0") != ""
}

func validFleetGitEndpoint(raw string) bool {
	if strings.ContainsAny(raw, "?#") || strings.Contains(raw, "::") ||
		strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 127 }) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || !strings.HasPrefix(u.Path, "/") || u.Path == "/" ||
		strings.ContainsFunc(u.Path, func(r rune) bool { return r < ' ' || r == 127 || r == '\\' }) {
		return false
	}
	switch u.Scheme {
	case "ssh":
		return u.Hostname() != "" && !strings.HasPrefix(u.Hostname(), "-")
	case "file":
		return u.Host == "" && filepath.IsAbs(filepath.FromSlash(u.Path))
	default:
		return false
	}
}

func fleetGitAuthority(ctx context.Context) error {
	if loss := CheckRunAuthority(ctx, nil); loss != nil {
		return loss
	}
	return context.Cause(ctx)
}
