package processtest

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const fleetWorker = "worker-1"

type fleetCLIFixture struct {
	project, cwd, home, config, db string
	hostFile, identity, launcher   string
	hostPublic, clientPublic       string
	secrets                        [][]byte
}

func newFleetCLIFixture(t *testing.T) fleetCLIFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fleetCLIFixture{
		project: filepath.Join(base, "project"), cwd: filepath.Join(base, "elsewhere"),
		home: filepath.Join(base, "home"), config: filepath.Join(base, "fleet.json"),
		hostFile: filepath.Join(base, "host.pub"), identity: filepath.Join(base, "identity"),
		launcher: filepath.Join(base, "fixed-launcher"),
	}
	f.db = filepath.Join(f.project, ".weft", "daemon.db")
	for _, dir := range []string{f.project, f.cwd, f.home} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.hostPublic = fleetFixtureKey(t, f.home, strings.TrimSuffix(f.hostFile, ".pub"))
	f.clientPublic = fleetFixtureKey(t, f.home, f.identity)
	key, err := os.ReadFile(f.identity)
	if err != nil {
		t.Fatal(err)
	}
	f.secrets = [][]byte{[]byte(filepath.Base(f.identity) + "-fleet-fixture-private-comment")}
	for _, line := range bytes.Split(key, []byte("\n")) {
		if len(line) >= 40 && !bytes.HasPrefix(line, []byte("---")) {
			f.secrets = append(f.secrets, line)
		}
	}
	if len(f.secrets) < 2 {
		t.Fatal("fixture private key contains no encoded canary")
	}
	if err := os.WriteFile(f.launcher, []byte("#!/bin/sh\nexit 91\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f.writeConfig(t, 2222, nil, nil)
	return f
}

func fleetFixtureKey(t *testing.T, home, path string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ssh-keygen", "-q", "-t", "ed25519",
		"-N", "", "-C", filepath.Base(path)+"-fleet-fixture-private-comment", "-f", path)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate offline SSH fixture: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(path + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 {
		t.Fatal("missing public key fixture")
	}
	public := strings.Join(fields[:2], " ")
	// #nosec G703 -- test-owned path under the fixture temp directory.
	if err := os.WriteFile(path+".pub", []byte(public+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return public
}

func (f fleetCLIFixture) writeConfig(t *testing.T, port int, top, worker map[string]any) {
	t.Helper()
	proposal := map[string]any{
		"host": "proposed.example", "port": port, "login": "dev",
		"host_public_key_files": []string{f.hostFile}, "identity_file": f.identity,
		"launcher_path": f.launcher, "launcher_profile": "pilot",
		"capacity": 1, "engines": []string{"codex"}, "native_scope_id": strings.Repeat("a", 64),
		"expected_build": "weft-fixture", "expected_contract": "1", "enrollment_id": "enrollment-1",
	}
	for k, v := range worker {
		proposal[k] = v
	}
	config := map[string]any{"project_root": f.project, "workers": map[string]any{fleetWorker: proposal}}
	for k, v := range top {
		config[k] = v
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.config, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f fleetCLIFixture) invoke(t *testing.T, args ...string) ([]byte, []byte, error) {
	t.Helper()
	cmd := storeCommand(t, f.cwd, f.home, append(append([]string{"worker", "fleet"}, args...), "--config", f.config)...)
	cmd.Env = runtimeenv.WorkerEnv(append(cmd.Env, "WEFT_DB="+filepath.Join(f.cwd, "wrong.db")))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	f.assertNoSecrets(t, stdout, stderr.Bytes())
	return stdout, stderr.Bytes(), err
}

func (f fleetCLIFixture) assertNoSecrets(t *testing.T, stdout, stderr []byte) {
	t.Helper()
	check := func(surface string, data []byte) {
		for _, secret := range f.secrets {
			if bytes.Contains(data, secret) {
				t.Fatalf("private canary exposed in %s", surface)
			}
		}
	}
	check("stdout", stdout)
	check("stderr", stderr)
	for _, path := range []string{f.db, filepath.Join(f.cwd, "wrong.db")} {
		for _, suffix := range []string{"", "-wal", "-journal"} {
			data, err := os.ReadFile(path + suffix)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			check(path+suffix, data)
		}
	}
}

func (f fleetCLIFixture) assertNoEnrollment(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(f.db); errors.Is(err, os.ErrNotExist) {
		return
	} else if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(f.db, "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var found int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='pool_fleet_enrollments'").Scan(&found); err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		return
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM pool_fleet_enrollments").Scan(&count); err != nil || count != 0 {
		t.Fatalf("offline command enrollment count = %d, err = %v, want zero", count, err)
	}
}

func TestWorkerFleetPrintSSH(t *testing.T) {
	f := newFleetCLIFixture(t)
	authorized := fmt.Sprintf(`restrict,command="%s" %s`, f.launcher, f.clientPublic)
	for _, tc := range []struct {
		name, host string
		port       int
	}{
		{"nondefault", "[proposed.example]:2222", 2222},
		{"default", "proposed.example", 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.writeConfig(t, tc.port, nil, nil)
			wantHost := tc.host + " " + f.hostPublic
			stdout, stderr, err := f.invoke(t, "enroll", fleetWorker, "--print-ssh", "--json")
			f.assertNoEnrollment(t)
			if err != nil || len(stderr) != 0 {
				t.Fatalf("print setup: %v, stderr = %q", err, stderr)
			}
			var got struct {
				Version        int      `json:"version"`
				KnownHosts     []string `json:"known_hosts"`
				AuthorizedKeys string   `json:"authorized_keys"`
			}
			decodeFleetObject(t, stdout, &got)
			if got.Version != 1 || !reflect.DeepEqual(got.KnownHosts, []string{wantHost}) || got.AuthorizedKeys != authorized {
				t.Fatal("setup differs from the expected v1 host pin and restricted public key")
			}
			stdout, stderr, err = f.invoke(t, "enroll", fleetWorker, "--print-ssh")
			f.assertNoEnrollment(t)
			if err != nil || len(stderr) != 0 || !strings.Contains(string(stdout), wantHost+"\n") ||
				!strings.Contains(string(stdout), authorized+"\n") {
				t.Fatalf("print text setup did not render both provisioning lines: %v, stderr = %q", err, stderr)
			}
		})
	}
}

func TestWorkerFleetListEmpty(t *testing.T) {
	f := newFleetCLIFixture(t)
	stdout, stderr, err := f.invoke(t, "list", "--output-format", "json")
	if err != nil || len(stderr) != 0 {
		t.Fatalf("list empty: %v, stderr = %q", err, stderr)
	}
	var got struct {
		Version     int               `json:"version"`
		Enrollments []json.RawMessage `json:"enrollments"`
	}
	decodeFleetObject(t, stdout, &got)
	if got.Version != 1 || got.Enrollments == nil || len(got.Enrollments) != 0 {
		t.Fatalf("empty list = %q, want v1 and an empty array", stdout)
	}
}

type fleetEnrollmentSummary struct {
	ProjectRoot         string   `json:"project_root"`
	EnrollmentID        string   `json:"enrollment_id"`
	WorkerID            string   `json:"worker_id"`
	Revision            uint64   `json:"revision"`
	State               string   `json:"state"`
	Host                string   `json:"host"`
	Port                int      `json:"port"`
	Login               string   `json:"login"`
	LauncherProfile     string   `json:"launcher_profile"`
	NativeScopeID       string   `json:"native_scope_id"`
	HostKeyFingerprints []string `json:"host_key_fingerprints"`
	IdentityFingerprint string   `json:"identity_fingerprint"`
	CreatedAt           string   `json:"created_at"`
	UpdatedAt           string   `json:"updated_at"`
	RevokedAt           *string  `json:"revoked_at"`
}

func TestWorkerFleetListCommitted(t *testing.T) {
	f := newFleetCLIFixture(t)
	committedPins := filepath.Join(f.home, "known_hosts")
	pins := []byte("committed.example " + f.hostPublic + "\n")
	if err := os.WriteFile(committedPins, pins, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := poolstore.Open(t.Context(), f.project, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	req := poolstore.EnrollRequest{
		ProjectRoot: f.project, EnrollmentID: "enrollment-1", WorkerID: fleetWorker,
		Host: "committed.example", Port: 22, Login: "dev",
		HostKeyFingerprints: []string{fleetKeyFingerprint(t, f.hostPublic)},
		PinFile:             committedPins, PinDigest: fmt.Sprintf("%x", sha256.Sum256(pins)),
		IdentityFile: f.identity, IdentityFingerprint: fleetKeyFingerprint(t, f.clientPublic),
		LauncherProfile: "committed-profile", ExpectedBuild: "weft-fixture", ExpectedContract: "1",
		Capacity: 1, Engines: []string{"codex"}, NativeScopeID: strings.Repeat("b", 64), UpdatedBy: "operator",
	}
	record, err := s.Enroll(t.Context(), req)
	if err != nil {
		t.Fatalf("seed committed enrollment: %v", err)
	}
	stdout, stderr, err := f.invoke(t, "list", "--output-format", "json")
	if err != nil || len(stderr) != 0 {
		t.Fatalf("list committed: %v, stderr = %q", err, stderr)
	}
	var got struct {
		Version     int                      `json:"version"`
		Enrollments []fleetEnrollmentSummary `json:"enrollments"`
	}
	decodeFleetObject(t, stdout, &got)
	want := fleetEnrollmentSummary{
		ProjectRoot: f.project, EnrollmentID: req.EnrollmentID, WorkerID: req.WorkerID,
		Revision: 1, State: "active", Host: req.Host, Port: req.Port, Login: req.Login,
		LauncherProfile: req.LauncherProfile, NativeScopeID: req.NativeScopeID,
		HostKeyFingerprints: req.HostKeyFingerprints, IdentityFingerprint: req.IdentityFingerprint,
		CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt,
	}
	if got.Version != 1 || !reflect.DeepEqual(got.Enrollments, []fleetEnrollmentSummary{want}) {
		t.Fatalf("list did not return only the committed v1 summary: %+v", got)
	}
	for _, args := range [][]string{{"list"}, {"list", "--output-format", "table"}} {
		stdout, stderr, err := f.invoke(t, args...)
		if err != nil || len(stderr) != 0 || !bytes.Contains(stdout, []byte(req.WorkerID)) ||
			bytes.Contains(stdout, []byte("proposed.example")) || bytes.Contains(stdout, []byte(f.identity)) ||
			bytes.Contains(stdout, []byte(committedPins)) {
			t.Fatalf("list table did not show the committed worker safely: %v, stderr = %q", err, stderr)
		}
	}
}

func fleetKeyFingerprint(t *testing.T, key string) string {
	t.Helper()
	wire, err := base64.StdEncoding.DecodeString(strings.Fields(key)[1])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(wire)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(digest[:])
}

func TestWorkerFleetStrictConfig(t *testing.T) {
	f := newFleetCLIFixture(t)
	canary := "fleet-confidential-unknown-field-8c0370b2"
	f.secrets = append(f.secrets, []byte(canary))
	for _, tc := range []struct {
		name        string
		top, worker map[string]any
	}{
		{name: "top-level", top: map[string]any{canary: true}},
		{name: "worker", worker: map[string]any{canary: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.writeConfig(t, 2222, tc.top, tc.worker)
			t.Run("enroll", func(t *testing.T) {
				f.requireRefusal(t, "FLEET_CONFIG_INVALID", "enroll", fleetWorker, "--print-ssh", "--json")
			})
			t.Run("list", func(t *testing.T) {
				f.requireRefusal(t, "FLEET_CONFIG_INVALID", "list", "--output-format", "json")
			})
		})
	}
}

func (f fleetCLIFixture) requireRefusal(t *testing.T, code string, args ...string) {
	t.Helper()
	stdout, stderr, err := f.invoke(t, args...)
	f.assertNoEnrollment(t)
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
		if _, ok := got.Error.Details["remote_exit_status"]; !ok || len(got.Error.Details) != 1 {
			t.Fatalf("missing-peer refusal details = %v, want only remote_exit_status", got.Error.Details)
		}
	} else if got.Error.Details != nil {
		t.Fatalf("refusal %s carries unexpected details %v", code, got.Error.Details)
	}
}

func decodeFleetObject(t *testing.T, raw []byte, target any) {
	t.Helper()
	if !json.Valid(raw) || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		t.Fatalf("want exactly one JSON object, got %q", raw)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		t.Fatalf("decode fleet v1 object: %v", err)
	}
}
