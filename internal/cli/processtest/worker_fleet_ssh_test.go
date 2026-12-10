//go:build darwin || linux

package processtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/fleetssh/fleetsshtest"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

type fleetSSHCLI struct {
	fleetCLIFixture
	sshd fleetsshtest.SSHD
}

type fleetMutationResult struct {
	Version              int                    `json:"version"`
	Operation            string                 `json:"operation"`
	Enrollment           fleetEnrollmentSummary `json:"enrollment"`
	RemoveAuthorizedKeys []string               `json:"remove_authorized_keys"`
}

// newFleetSSHCLI points the fleet configuration at a real sshd whose forced
// command serves this test binary's readiness peer.
func newFleetSSHCLI(t *testing.T) fleetSSHCLI {
	t.Helper()
	f := fleetSSHCLI{fleetCLIFixture: newFleetCLIFixture(t), sshd: fleetsshtest.Start(t)}
	key, err := os.ReadFile(f.sshd.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(key, []byte("\n")) {
		if len(line) >= 40 && !bytes.HasPrefix(line, []byte("---")) {
			f.secrets = append(f.secrets, line)
		}
	}
	f.writeSSHConfig(t, nil)
	f.writePeerProfile(t, strings.Repeat("a", 64))
	return f
}

func (f fleetSSHCLI) writeSSHConfig(t *testing.T, worker map[string]any) {
	t.Helper()
	proposal := map[string]any{
		"host": f.sshd.Host, "login": f.sshd.User,
		"host_public_key_files": []string{f.sshd.HostKey + ".pub"}, "identity_file": f.sshd.ClientKey,
	}
	for k, v := range worker {
		proposal[k] = v
	}
	f.writeConfig(t, f.sshd.Port, nil, proposal)
}

func (f fleetSSHCLI) writePeerProfile(t *testing.T, scope string) {
	t.Helper()
	raw, err := json.Marshal(fleetPeerProfile{
		EnrollmentID: "enrollment-1", Contract: "1", Build: "weft-fixture", Profile: "pilot",
		NativeScope: scope, WorkerID: fleetWorker, Engines: []string{"codex"}, Capacity: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	fleetsshtest.WriteFile(t, f.sshd.Dir, fleetPeerProfileFile, string(raw), 0o600)
}

// authorize adds a restricted authorized_keys line for key beside the
// fixture's original one.
func (f fleetSSHCLI) authorize(t *testing.T, key string) {
	t.Helper()
	path := filepath.Join(f.sshd.Dir, "authorized_keys")
	authorized, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	current := fleetsshtest.PublicKey(t, f.sshd.ClientKey)
	line := bytes.Replace(authorized, []byte(current), []byte(fleetsshtest.PublicKey(t, key)), 1)
	fleetsshtest.WriteFile(t, f.sshd.Dir, "authorized_keys", string(authorized)+string(line), 0o600)
}

func (f fleetSSHCLI) breakPeer(t *testing.T) {
	t.Helper()
	fleetsshtest.WriteFile(t, f.sshd.Dir, "launch", "#!/bin/sh\nexec "+fleetsshtest.ShellQuote(filepath.Join(f.sshd.Dir, "missing", "weft"))+" worker ssh-peer\n", 0o700)
}

func (f fleetSSHCLI) mutate(t *testing.T, operation string, args ...string) fleetMutationResult {
	t.Helper()
	return f.mutateAs(t, operation, operation, args...)
}

func (f fleetSSHCLI) mutateAs(t *testing.T, command, operation string, args ...string) fleetMutationResult {
	t.Helper()
	stdout, stderr, err := f.invoke(t, append([]string{command, fleetWorker, "--json"}, args...)...)
	if err != nil || len(stderr) != 0 {
		t.Fatalf("%s: %v, stderr = %q", operation, err, stderr)
	}
	var got fleetMutationResult
	decodeFleetObject(t, stdout, &got)
	if got.Version != 1 || got.Operation != operation || got.RemoveAuthorizedKeys == nil {
		t.Fatalf("%s result = %+v, want a v1 %s object", operation, got, operation)
	}
	return got
}

func (f fleetCLIFixture) refusal(t *testing.T, code string, args ...string) string {
	t.Helper()
	stdout, stderr, err := f.invoke(t, args...)
	var status *exec.ExitError
	if !errors.As(err, &status) || len(stdout) != 0 {
		t.Fatalf("want nonzero exit and empty stdout, got %v, stdout = %q, stderr = %q", err, stdout, stderr)
	}
	var got struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	decodeFleetObject(t, stderr, &got)
	if got.Error.Code != code || strings.TrimSpace(got.Error.Message) == "" {
		t.Fatalf("refusal = %+v, want %s and a message", got.Error, code)
	}
	if code == "FLEET_PEER_UNAVAILABLE" {
		if !strings.Contains(got.Error.Message, "weft worker ssh-peer") || len(got.Error.Details) != 1 {
			t.Fatalf("missing-peer refusal %+v must name weft worker ssh-peer and carry only the remote exit status", got.Error)
		}
		if status, ok := got.Error.Details["remote_exit_status"].(float64); !ok || status == 0 || status == 255 {
			t.Fatalf("missing-peer remote_exit_status = %v", got.Error.Details["remote_exit_status"])
		}
	} else if got.Error.Details != nil {
		t.Fatalf("refusal %s carries unexpected details %v", code, got.Error.Details)
	}
	return got.Error.Message
}

func (f fleetCLIFixture) committed(t *testing.T) poolstore.Enrollment {
	t.Helper()
	s, err := poolstore.Open(t.Context(), f.project, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	record, err := s.Get(t.Context(), f.project, fleetWorker)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestWorkerFleetEnrollmentLifecycleOverSSH(t *testing.T) {
	f := newFleetSSHCLI(t)
	original := fleetKeyFingerprint(t, fleetsshtest.PublicKey(t, f.sshd.ClientKey))

	enrolled := f.mutate(t, "enroll").Enrollment
	if enrolled.Revision != 1 || enrolled.State != "active" || enrolled.EnrollmentID != "enrollment-1" ||
		enrolled.IdentityFingerprint != original || enrolled.Port != f.sshd.Port ||
		!reflect.DeepEqual(enrolled.HostKeyFingerprints, []string{fleetKeyFingerprint(t, fleetsshtest.PublicKey(t, f.sshd.HostKey))}) {
		t.Fatalf("enrolled = %+v", enrolled)
	}
	record := f.committed(t)
	if pins, err := os.ReadFile(record.PinFile); err != nil || !strings.HasPrefix(record.PinFile, filepath.Join(f.project, ".weft", "fleet")+"/") ||
		!bytes.Contains(pins, []byte(strings.Join(strings.Fields(fleetsshtest.PublicKey(t, f.sshd.HostKey))[:2], " "))) {
		t.Fatalf("committed pin file %q is not the published private pin file: %v", record.PinFile, err)
	}
	f.refusal(t, "FLEET_ENROLLMENT_MISMATCH", "enroll", fleetWorker, "--json")

	successor := fleetsshtest.MakeKey(t, f.sshd.Keygen, f.sshd.Dir, "successor")
	// Previewing setup needs no revision and changes nothing.
	for _, args := range [][]string{
		{"rotate", fleetWorker, "--successor-key-file", successor, "--print-ssh", "--json"},
		{"re-enroll", fleetWorker, "--print-ssh", "--json"},
	} {
		stdout, stderr, err := f.invoke(t, args...)
		if err != nil || len(stderr) != 0 || !bytes.Contains(stdout, []byte(`"authorized_keys"`)) {
			t.Fatalf("%s --print-ssh: %v, stdout = %q, stderr = %q", args[0], err, stdout, stderr)
		}
		if after := f.committed(t); !reflect.DeepEqual(after, record) {
			t.Fatalf("%s --print-ssh changed the enrollment", args[0])
		}
	}
	f.authorize(t, successor)
	f.refusal(t, "FLEET_ENROLLMENT_MISMATCH", "rotate", fleetWorker, "--expected-revision", "9", "--successor-key-file", successor, "--json")
	// A changed committed pin file is never dialed with.
	pins, err := os.ReadFile(record.PinFile)
	if err != nil {
		t.Fatal(err)
	}
	fleetsshtest.WriteFile(t, filepath.Dir(record.PinFile), filepath.Base(record.PinFile), string(pins)+"# changed\n", 0o600)
	f.refusal(t, "FLEET_HOST_PIN_MISSING", "rotate", fleetWorker, "--expected-revision", "1", "--successor-key-file", successor, "--json")
	fleetsshtest.WriteFile(t, filepath.Dir(record.PinFile), filepath.Base(record.PinFile), string(pins), 0o600)
	rotated := f.mutate(t, "rotate", "--expected-revision", "1", "--successor-key-file", successor)
	next := fleetKeyFingerprint(t, fleetsshtest.PublicKey(t, successor))
	if rotated.Enrollment.Revision != 2 || rotated.Enrollment.State != "active" || rotated.Enrollment.IdentityFingerprint != next ||
		!reflect.DeepEqual(rotated.RemoveAuthorizedKeys, []string{original}) {
		t.Fatalf("rotated = %+v", rotated)
	}

	if msg := f.refusal(t, "FLEET_ENROLLMENT_MISMATCH", "revoke", fleetWorker, "--expected-revision", "9", "--json"); !strings.Contains(msg, "current revision") {
		t.Fatalf("stale revoke refusal %q does not direct the operator to the current revision", msg)
	}
	revoked := f.mutate(t, "revoke", "--expected-revision", "2")
	if revoked.Enrollment.Revision != 3 || revoked.Enrollment.State != "revoked" || revoked.Enrollment.RevokedAt == nil ||
		!reflect.DeepEqual(revoked.RemoveAuthorizedKeys, []string{next}) {
		t.Fatalf("revoked = %+v", revoked)
	}
	f.refusal(t, "FLEET_ENROLLMENT_REVOKED", "rotate", fleetWorker, "--expected-revision", "3", "--successor-key-file", successor, "--json")
	f.assertRevokeReceipt(t, 2)

	reenrolled := f.mutate(t, "re-enroll", "--expected-revision", "3")
	if reenrolled.Enrollment.Revision != 4 || reenrolled.Enrollment.State != "active" || reenrolled.Enrollment.RevokedAt != nil ||
		reenrolled.Enrollment.EnrollmentID != "enrollment-1" || reenrolled.Enrollment.IdentityFingerprint != original {
		t.Fatalf("re-enrolled = %+v", reenrolled)
	}
	f.refusal(t, "FLEET_ENROLLMENT_MISMATCH", "re-enroll", fleetWorker, "--expected-revision", "4", "--json")
}

func (f fleetCLIFixture) assertRevokeReceipt(t *testing.T, expected uint64) {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(f.db, "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var key string
	var count int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*),max(op_key) FROM pool_operations WHERE kind='fleet-revoke'`).
		Scan(&count, &key); err != nil || count != 1 || key != strconv.FormatUint(expected, 10) {
		t.Fatalf("revoke receipts = %d with key %q, %v", count, key, err)
	}
}

// Against a real host without a peer, activation, rotation and re-enrollment
// refuse with the typed FLEET_PEER_UNAVAILABLE and commit nothing, while
// revoke and list stay fully usable.
func TestWorkerFleetMissingPeerIsTypedOverSSH(t *testing.T) {
	f := newFleetSSHCLI(t)
	f.breakPeer(t)
	f.requireRefusal(t, "FLEET_PEER_UNAVAILABLE", "enroll", fleetWorker, "--json")
	f.refusal(t, "FLEET_PEER_UNAVAILABLE", "enroll", fleetWorker)

	g := newFleetSSHCLI(t)
	g.mutate(t, "enroll")
	g.breakPeer(t)
	successor := fleetsshtest.MakeKey(t, g.sshd.Keygen, g.sshd.Dir, "successor")
	g.authorize(t, successor)
	before := g.committed(t)
	g.refusal(t, "FLEET_PEER_UNAVAILABLE", "rotate", fleetWorker, "--expected-revision", "1", "--successor-key-file", successor, "--json")
	if after := g.committed(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("failed rotation proof changed the enrollment from %+v to %+v", before, after)
	}
	g.mutate(t, "revoke", "--expected-revision", "1")
	g.refusal(t, "FLEET_PEER_UNAVAILABLE", "re-enroll", fleetWorker, "--expected-revision", "2", "--json")
	if after := g.committed(t); after.State != "revoked" || after.Revision != 2 {
		t.Fatalf("failed re-enrollment proof changed the enrollment to %+v", after)
	}
	stdout, stderr, err := g.invoke(t, "list", "--output-format", "json")
	if err != nil || len(stderr) != 0 || !bytes.Contains(stdout, []byte(`"state":"revoked"`)) {
		t.Fatalf("list after refused proofs: %v, stdout = %q, stderr = %q", err, stdout, stderr)
	}
}

func TestWorkerFleetRotateAbortClearsStagedCandidate(t *testing.T) {
	f := newFleetSSHCLI(t)
	f.mutate(t, "enroll")
	record := f.committed(t)
	s, err := poolstore.Open(t.Context(), f.project, nil)
	if err != nil {
		t.Fatal(err)
	}
	next := record.EnrollRequest
	next.IdentityFile = fleetsshtest.MakeKey(t, f.sshd.Keygen, f.sshd.Dir, "interrupted")
	next.IdentityFingerprint = fleetKeyFingerprint(t, fleetsshtest.PublicKey(t, next.IdentityFile))
	fence := poolstore.EnrollmentFence{ProjectRoot: f.project, EnrollmentID: record.EnrollmentID, Revision: 1, AuthorityEpoch: 1}
	if _, err := s.StageEnrollment(t.Context(), fence, next); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if staged := f.committed(t); staged.State != "rotating" {
		t.Fatalf("fixture did not stage a rotation: %+v", staged)
	}
	f.refusal(t, "FLEET_ARGUMENT_INVALID", "rotate", fleetWorker, "--expected-revision", "1", "--abort",
		"--successor-key-file", next.IdentityFile, "--json")
	aborted := f.mutateAs(t, "rotate", "rotate-abort", "--expected-revision", "1", "--abort")
	if aborted.Enrollment.State != "active" || aborted.Enrollment.Revision != 1 ||
		aborted.Enrollment.IdentityFingerprint != record.IdentityFingerprint || len(aborted.RemoveAuthorizedKeys) != 0 {
		t.Fatalf("aborted rotation = %+v", aborted)
	}
	f.refusal(t, "FLEET_ENROLLMENT_MISMATCH", "rotate", fleetWorker, "--expected-revision", "1", "--abort", "--json")
}
