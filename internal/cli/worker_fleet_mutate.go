package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/fleetssh"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const fleetReadinessBudget = 30 * time.Second

var (
	errFleetNotEnrolled = &transport.ProtocolError{
		Code: "FLEET_ENROLLMENT_MISMATCH", Message: "the worker has no committed enrollment in this project. Run weft worker fleet enroll",
	}
	errFleetAlreadyEnrolled = &transport.ProtocolError{
		Code: "FLEET_ENROLLMENT_MISMATCH", Message: "the worker is already enrolled. Use rotate, revoke or re-enroll",
	}
	errFleetRevisionChanged = &transport.ProtocolError{
		Code: "FLEET_ENROLLMENT_MISMATCH", Message: "the committed enrollment changed. Run weft worker fleet list and retry with its current revision",
	}
	errFleetNotReenrollable = &transport.ProtocolError{
		Code: "FLEET_ENROLLMENT_MISMATCH", Message: "re-enroll replaces a revoked enrollment or one whose native scope changed. Use rotate to change its key",
	}
	errFleetPinFile = &transport.ProtocolError{
		Code: "FLEET_HOST_PIN_MISSING", Message: "the committed host pin file is missing or changed. Re-enroll with freshly verified host keys",
	}
	errFleetRevoked = &transport.ProtocolError{
		Code: "FLEET_ENROLLMENT_REVOKED", Message: "the enrollment is revoked. Run weft worker fleet re-enroll",
	}
)

// fleetRefusalMessages are fixed, actionable texts for codes the store and
// the SSH readiness proof return. Their own messages are never relayed.
var fleetRefusalMessages = map[string]string{
	"FLEET_HOST_PIN_MISMATCH":   "the worker host key does not match the verified pins",
	"FLEET_HOST_PIN_MISSING":    "the SSH host pins are missing or contain a wildcard or CA entry",
	"FLEET_CLIENT_KEY_REJECTED": "the worker host rejected the client key. Install its restricted authorized_keys line",
	"FLEET_BUILD_MISMATCH":      "the worker presented a different build than the enrollment expects",
	"FLEET_CONTRACT_MISMATCH":   "the worker presented a different fleet contract than the enrollment expects",
	"FLEET_ENROLLMENT_MISMATCH": "the worker's registration does not match the proposed enrollment",
	"FLEET_WRONG_MODE":          "the worker host's launcher is not in fleet peer mode",
	"FLEET_SSH_CONFIG_INVALID":  "the fleet SSH configuration is invalid",
	"FLEET_SSH_FAILED":          "the SSH connection to the worker host failed",
	"FLEET_PREFLIGHT_FAILED":    "the worker host's launcher refused the readiness channel",
	"FLEET_PREFLIGHT_TIMEOUT":   "the worker host did not complete the readiness proof in time",
}

var workerFleetRotateCmd = &cobra.Command{
	Use: "rotate WORKER_ID", Short: "Prove and promote a successor client key", RunE: unboundInvocation,
}
var workerFleetRevokeCmd = &cobra.Command{
	Use: "revoke WORKER_ID", Short: "Fence an enrollment and every session it admitted", RunE: unboundInvocation,
}
var workerFleetReenrollCmd = &cobra.Command{
	Use: "re-enroll WORKER_ID", Short: "Replace a revoked or scope-changed enrollment after a fresh proof", RunE: unboundInvocation,
}

func init() {
	for _, cmd := range []*cobra.Command{workerFleetRotateCmd, workerFleetRevokeCmd, workerFleetReenrollCmd} {
		cmd.Flags().Uint64("expected-revision", 0, "the committed enrollment revision this change replaces")
		cmd.Flags().Bool("json", false, "emit the versioned result object")
	}
	workerFleetRotateCmd.Flags().String("successor-key-file", "", "absolute path of the successor client identity")
	workerFleetRotateCmd.Flags().Bool("abort", false, "clear a staged successor without promoting it")
	for _, cmd := range []*cobra.Command{workerFleetRotateCmd, workerFleetReenrollCmd} {
		cmd.Flags().Bool("print-ssh", false, "print public SSH provisioning without changing the enrollment")
	}
}

// fleetMutationResult is the v1 object every enrollment mutation emits.
// RemoveAuthorizedKeys names client keys the operator should now remove
// from the worker host's authorized_keys.
type fleetMutationResult struct {
	Version              int                    `json:"version"`
	Operation            string                 `json:"operation"`
	Enrollment           fleetEnrollmentSummary `json:"enrollment"`
	RemoveAuthorizedKeys []string               `json:"remove_authorized_keys"`
}

type fleetMutation struct {
	cmd      *cobra.Command
	cfg      fleetConfig
	workerID string
	proposal fleetProposal
	store    *poolstore.Store
}

// openFleetMutation resolves the strict config and opens the project's pool
// store inside a maintenance scope. The caller must call finish.
func openFleetMutation(cmd *cobra.Command, workerID, role string, inputs runtimepath.Inputs) (*fleetMutation, func(), error) {
	path, _ := cmd.Flags().GetString("config")
	cfg, err := loadFleetConfig(path)
	if err != nil {
		return nil, nil, err
	}
	proposal, ok := cfg.Workers[workerID]
	if !ok {
		return nil, nil, errFleetWorker
	}
	journal := filepath.Join(cfg.ProjectRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	if err := validateIssuerJournalScope(journal); err != nil {
		return nil, nil, errFleetStore
	}
	finishScope, err := maintenanceCommandScope(cmd, cfg.ProjectRoot, role, inputs)
	if err != nil {
		return nil, nil, errFleetStore
	}
	store, err := poolstore.Open(cmd.Context(), cfg.ProjectRoot, nil)
	if err != nil {
		finishScope()
		return nil, nil, errFleetStore
	}
	m := &fleetMutation{cmd: cmd, cfg: cfg, workerID: workerID, proposal: proposal, store: store}
	return m, func() { _ = store.Close(); finishScope() }, nil
}

func fleetExpectedRevision(cmd *cobra.Command) (uint64, error) {
	revision, _ := cmd.Flags().GetUint64("expected-revision")
	if revision == 0 {
		return 0, errFleetArguments
	}
	return revision, nil
}

func fleetOperator(operation string) string { return "weft worker fleet " + operation }

// committed reads the enrollment and checks the operator's expected revision.
func (m *fleetMutation) committed(expected uint64) (poolstore.Enrollment, poolstore.EnrollmentFence, error) {
	record, err := m.store.Get(m.cmd.Context(), m.cfg.ProjectRoot, m.workerID)
	if errors.Is(err, poolstore.ErrNotFound) {
		return poolstore.Enrollment{}, poolstore.EnrollmentFence{}, errFleetNotEnrolled
	}
	if err != nil {
		return poolstore.Enrollment{}, poolstore.EnrollmentFence{}, errFleetStore
	}
	if record.Revision != expected {
		return poolstore.Enrollment{}, poolstore.EnrollmentFence{}, errFleetRevisionChanged
	}
	epoch, err := m.store.AuthorityEpoch(m.cmd.Context())
	if err != nil {
		return poolstore.Enrollment{}, poolstore.EnrollmentFence{}, errFleetStore
	}
	return record, poolstore.EnrollmentFence{
		ProjectRoot: record.ProjectRoot, EnrollmentID: record.EnrollmentID, Revision: record.Revision, AuthorityEpoch: epoch,
	}, nil
}

// proposedRequest verifies the proposal's host keys and client identity and
// publishes the pins as an immutable file the enrollment will reference.
func (m *fleetMutation) proposedRequest(operation string) (poolstore.EnrollRequest, error) {
	ctx, cancel := context.WithTimeout(m.cmd.Context(), 10*time.Second)
	defer cancel()
	p := m.proposal
	pins, err := verifiedFleetHostPins(ctx, p)
	if err != nil {
		return poolstore.EnrollRequest{}, err
	}
	key, err := fleetClientPublicKey(ctx, p.IdentityFile)
	if err != nil {
		return poolstore.EnrollRequest{}, err
	}
	pinFile, pinDigest, err := publishFleetPins(m.cfg.ProjectRoot, pins)
	if err != nil {
		return poolstore.EnrollRequest{}, err
	}
	return poolstore.EnrollRequest{
		ProjectRoot: m.cfg.ProjectRoot, EnrollmentID: p.EnrollmentID, WorkerID: m.workerID,
		Host: p.Host, Port: p.Port, Login: p.Login, HostKeyFingerprints: pins.fingerprints,
		PinFile: pinFile, PinDigest: pinDigest, IdentityFile: p.IdentityFile, IdentityFingerprint: fleetKeyFingerprint(key),
		LauncherProfile: p.LauncherProfile, ExpectedBuild: p.ExpectedBuild, ExpectedContract: p.ExpectedContract,
		Capacity: p.Capacity, Engines: p.Engines, NativeScopeID: p.NativeScopeID, UpdatedBy: fleetOperator(operation),
	}, nil
}

// probe proves readiness on a no-lease channel for req at the given revision.
func (m *fleetMutation) probe(req poolstore.EnrollRequest, revision, epoch uint64) (fleetssh.ReadinessResult, error) {
	sshConfig, err := fleetInertSSHConfig(m.cfg.ProjectRoot)
	if err != nil {
		return fleetssh.ReadinessResult{}, err
	}
	snapshot := fleetssh.Enrollment{
		ID: req.EnrollmentID, Project: req.ProjectRoot, Build: req.ExpectedBuild, Contract: req.ExpectedContract,
		Profile: req.LauncherProfile, NativeOrigin: req.NativeScopeID, Revision: revision, AuthorityEpoch: epoch,
		Worker: daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{
			WorkerID: req.WorkerID, Engines: req.Engines, MaxParallel: req.Capacity,
		}},
	}
	cfg := fleetssh.SSHConfig{
		Host: req.Host, Port: req.Port, User: req.Login, ConfigFile: sshConfig,
		KnownHostsFile: req.PinFile, IdentityFile: req.IdentityFile,
	}
	ctx, cancel := context.WithTimeout(m.cmd.Context(), fleetReadinessBudget)
	defer cancel()
	return fleetssh.ProbeReadiness(ctx, cfg, snapshot, nil)
}

func (m *fleetMutation) emit(operation string, record poolstore.Enrollment, remove []string, text string) error {
	if remove == nil {
		remove = []string{}
	}
	if jsonMode, _ := m.cmd.Flags().GetBool("json"); jsonMode {
		return json.NewEncoder(m.cmd.OutOrStdout()).Encode(fleetMutationResult{
			Version: fleetOutputVersion, Operation: operation,
			Enrollment: summarizeFleet([]poolstore.Enrollment{record}).Enrollments[0], RemoveAuthorizedKeys: remove,
		})
	}
	line := fmt.Sprintf("%s: worker %s is %s at revision %d", text, record.WorkerID, record.State, record.Revision)
	if len(remove) > 0 {
		line += "\nremove these client keys from the worker host's authorized_keys: " + strings.Join(remove, ", ")
	}
	_, err := fmt.Fprintln(m.cmd.OutOrStdout(), line)
	return err
}

func runWorkerFleetActivate(cmd *cobra.Command, workerID string, inputs runtimepath.Inputs) error {
	m, finish, err := openFleetMutation(cmd, workerID, "fleet-enroll", inputs)
	if err != nil {
		return err
	}
	defer finish()
	if _, err := m.store.Get(cmd.Context(), m.cfg.ProjectRoot, workerID); err == nil {
		return errFleetAlreadyEnrolled
	} else if !errors.Is(err, poolstore.ErrNotFound) {
		return errFleetStore
	}
	req, err := m.proposedRequest("enroll")
	if err != nil {
		return err
	}
	epoch, err := m.store.AuthorityEpoch(cmd.Context())
	if err != nil {
		return errFleetStore
	}
	proof, err := m.probe(req, 1, epoch)
	if err != nil {
		return fleetRefusal(err)
	}
	record, err := m.store.Activate(cmd.Context(), req, proof)
	if err != nil {
		return fleetRefusal(err)
	}
	return m.emit("enroll", record, nil, "enrolled")
}

func runWorkerFleetRotate(cmd *cobra.Command, args []string, inputs runtimepath.Inputs) error {
	successor, _ := cmd.Flags().GetString("successor-key-file")
	abort, _ := cmd.Flags().GetBool("abort")
	printSSH, _ := cmd.Flags().GetBool("print-ssh")
	if abort == (successor != "") || abort && printSSH || successor != "" && !validFleetPath(successor) {
		return errFleetArguments
	}
	// Rendering the successor's setup reads no enrollment and needs no revision.
	if printSSH {
		return printFleetSuccessorSSH(cmd, args[0], successor)
	}
	expected, err := fleetExpectedRevision(cmd)
	if err != nil {
		return err
	}
	m, finish, err := openFleetMutation(cmd, args[0], "fleet-rotate", inputs)
	if err != nil {
		return err
	}
	defer finish()
	record, fence, err := m.committed(expected)
	if err != nil {
		return err
	}
	if abort {
		pending, err := m.store.PendingRotation(cmd.Context(), fence)
		if err != nil {
			return fleetRefusal(err)
		}
		if err := m.store.AbortEnrollmentProof(cmd.Context(), pending); err != nil {
			return fleetRefusal(err)
		}
		return m.emitCurrent("rotate-abort", nil, "rotation aborted")
	}
	if record.State == "revoked" {
		return errFleetRevoked
	}
	if err := verifyCommittedPins(record); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	key, err := fleetClientPublicKey(ctx, successor)
	cancel()
	if err != nil {
		return err
	}
	next := record.EnrollRequest
	next.IdentityFile, next.IdentityFingerprint, next.UpdatedBy = successor, fleetKeyFingerprint(key), fleetOperator("rotate")
	pending, err := m.store.StageEnrollment(cmd.Context(), fence, next)
	if err != nil {
		return fleetRefusal(err)
	}
	proof, proofErr := m.probe(next, record.Revision, fence.AuthorityEpoch)
	promoted, err := m.store.CompleteEnrollmentProof(cmd.Context(), pending, proof, proofErr)
	if err != nil {
		return fleetRefusal(err)
	}
	return m.emit("rotate", promoted, []string{record.IdentityFingerprint}, "rotated")
}

func runWorkerFleetRevoke(cmd *cobra.Command, args []string, inputs runtimepath.Inputs) error {
	expected, err := fleetExpectedRevision(cmd)
	if err != nil {
		return err
	}
	m, finish, err := openFleetMutation(cmd, args[0], "fleet-revoke", inputs)
	if err != nil {
		return err
	}
	defer finish()
	// Name an unknown worker or a stale revision precisely. Revoke rechecks
	// both under its own transaction.
	if record, _, err := m.committed(expected); err != nil {
		return err
	} else if record.State == "revoked" {
		return errFleetRevoked
	}
	receipt, err := m.store.Revoke(cmd.Context(), poolstore.RevokeRequest{
		ProjectRoot: m.cfg.ProjectRoot, WorkerID: args[0], ExpectedRevision: expected, UpdatedBy: fleetOperator("revoke"),
	})
	if errors.Is(err, poolstore.ErrConflict) {
		return errFleetRevisionChanged
	}
	if err != nil {
		return fleetRefusal(err)
	}
	return m.emitCurrent("revoke", receipt.AuthorizedKeyFingerprints, "revoked")
}

func runWorkerFleetReenroll(cmd *cobra.Command, args []string, inputs runtimepath.Inputs) error {
	if printSSH, _ := cmd.Flags().GetBool("print-ssh"); printSSH {
		return runWorkerFleetPrintSSH(cmd, args[0])
	}
	expected, err := fleetExpectedRevision(cmd)
	if err != nil {
		return err
	}
	m, finish, err := openFleetMutation(cmd, args[0], "fleet-re-enroll", inputs)
	if err != nil {
		return err
	}
	defer finish()
	record, fence, err := m.committed(expected)
	if err != nil {
		return err
	}
	if record.State == "rotating" || record.State != "revoked" && record.NativeScopeID == m.proposal.NativeScopeID ||
		record.EnrollmentID != m.proposal.EnrollmentID {
		return errFleetNotReenrollable
	}
	next, err := m.proposedRequest("re-enroll")
	if err != nil {
		return err
	}
	pending, err := m.store.StageEnrollment(cmd.Context(), fence, next)
	if err != nil {
		return fleetRefusal(err)
	}
	proof, proofErr := m.probe(next, pending.Revision, fence.AuthorityEpoch)
	promoted, err := m.store.CompleteEnrollmentProof(cmd.Context(), pending, proof, proofErr)
	if err != nil {
		return fleetRefusal(err)
	}
	return m.emit("re-enroll", promoted, nil, "re-enrolled")
}

func (m *fleetMutation) emitCurrent(operation string, remove []string, text string) error {
	record, err := m.store.Get(m.cmd.Context(), m.cfg.ProjectRoot, m.workerID)
	if err != nil {
		return errFleetStore
	}
	return m.emit(operation, record, remove, text)
}

func printFleetSuccessorSSH(cmd *cobra.Command, workerID, successor string) error {
	path, _ := cmd.Flags().GetString("config")
	cfg, err := loadFleetConfig(path)
	if err != nil {
		return err
	}
	proposal, ok := cfg.Workers[workerID]
	if !ok {
		return errFleetWorker
	}
	proposal.IdentityFile = successor
	return printFleetSetup(cmd, proposal)
}

// fleetRefusal maps a store or readiness error to one public refusal with a
// fixed message. Untyped failures are reported as a store failure.
func fleetRefusal(err error) error {
	var scope *fleetssh.ScopeChanged
	if errors.As(err, &scope) {
		return &transport.ProtocolError{Code: scope.ErrorCode(), Message: scope.Error()}
	}
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		code := coded.ErrorCode()
		if code == errFleetRevoked.Code {
			return errFleetRevoked
		}
		var public *transport.ProtocolError
		if errors.As(err, &public) && public.Code == "FLEET_PEER_UNAVAILABLE" {
			return public
		}
		if message, ok := fleetRefusalMessages[code]; ok {
			return &transport.ProtocolError{Code: code, Message: message}
		}
		return &transport.ProtocolError{Code: "FLEET_PREFLIGHT_FAILED", Message: fleetRefusalMessages["FLEET_PREFLIGHT_FAILED"]}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &transport.ProtocolError{Code: "FLEET_PREFLIGHT_TIMEOUT", Message: fleetRefusalMessages["FLEET_PREFLIGHT_TIMEOUT"]}
	}
	if errors.Is(err, poolstore.ErrConflict) {
		return errFleetAlreadyEnrolled
	}
	return errFleetStore
}

const (
	fleetDirName      = "fleet"
	fleetPinsDirName  = "pins"
	fleetSSHConfig    = "ssh_config"
	fleetInertContent = "# weft worker fleet: an inert OpenSSH configuration. Every option is passed on the command line.\n"
	fleetPinMaxBytes  = 64 << 10
)

func fleetDirPath(project string) string {
	return filepath.Join(project, storepaths.DirName, fleetDirName)
}

// fleetPrivateDir opens <project>/.weft/fleet, creating it owner-private.
func fleetPrivateDir(project string) (*os.Root, error) {
	weft, err := os.OpenRoot(filepath.Join(project, storepaths.DirName))
	if err != nil {
		return nil, errFleetStore
	}
	defer func() { _ = weft.Close() }()
	for _, dir := range []string{fleetDirName, filepath.Join(fleetDirName, fleetPinsDirName)} {
		if err := weft.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, errFleetStore
		}
	}
	root, err := weft.OpenRoot(fleetDirName)
	if err != nil {
		return nil, errFleetStore
	}
	return root, nil
}

// writeFleetImmutable creates name with content, or verifies an existing
// file holds exactly that content. It never rewrites a published file.
func writeFleetImmutable(root *os.Root, dir, name string, content []byte) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, writeErr := file.Write(content)
		if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
			_ = root.Remove(name)
			return errFleetStore
		}
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return errFleetStore
	}
	existing, err := readFleetFile(filepath.Join(dir, name), fleetPinMaxBytes)
	if err != nil || string(existing) != string(content) {
		return errFleetPinFile
	}
	return nil
}

// publishFleetPins writes verified known_hosts entries to a content-addressed
// file under the project's private fleet directory.
func publishFleetPins(project string, pins fleetHostPins) (string, string, error) {
	content := []byte(strings.Join(pins.knownHosts, "\n") + "\n")
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	root, err := fleetPrivateDir(project)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Join(fleetPinsDirName, digest+".known_hosts")
	if err := writeFleetImmutable(root, fleetDirPath(project), name, content); err != nil {
		return "", "", err
	}
	return filepath.Join(fleetDirPath(project), name), digest, nil
}

func fleetInertSSHConfig(project string) (string, error) {
	root, err := fleetPrivateDir(project)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	if err := writeFleetImmutable(root, fleetDirPath(project), fleetSSHConfig, []byte(fleetInertContent)); err != nil {
		return "", errFleetStore
	}
	return filepath.Join(fleetDirPath(project), fleetSSHConfig), nil
}

// verifyCommittedPins checks the committed pin file against its digest
// before any dial that uses it.
func verifyCommittedPins(record poolstore.Enrollment) error {
	raw, err := readFleetFile(record.PinFile, fleetPinMaxBytes)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != record.PinDigest {
		return errFleetPinFile
	}
	return nil
}

func printFleetSetup(cmd *cobra.Command, proposal fleetProposal) error {
	setup, err := provisionFleetSSH(cmd.Context(), proposal)
	if err != nil {
		return err
	}
	if jsonMode, _ := cmd.Flags().GetBool("json"); jsonMode {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(setup)
	}
	_, err = io.WriteString(cmd.OutOrStdout(), strings.Join(setup.KnownHosts, "\n")+"\n"+setup.AuthorizedKeys+"\n")
	return err
}
