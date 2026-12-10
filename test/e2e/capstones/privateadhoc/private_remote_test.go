//go:build darwin || linux

package privateadhoc

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/internal/storepaths"
)

const authenticationFailure = "remote_baseline_authentication_failed"

func privateRemote(t *testing.T, binary string) {
	f := newFixture(t, binary)
	actions, rejected, authenticated := f.installPrivateRemote(t)
	t.Cleanup(func() { f.scanEvidence(t) })
	// Credentialed completion predates this fix. This arm checks sentinel leakage and isolation.
	completed := f.task(t, "credentialed dispatch")
	result := f.run(t, f.dispatch(completed)...)
	f.complete(t, completed, result)
	if result.stderr.Len() == 0 {
		t.Fatal("credentialed dispatch produced no stderr to check at DEBUG level")
	}
	if authenticated.Load() == 0 || !slices.Contains(strings.Fields(string(read(t, actions))), "get") {
		t.Fatal("the fixture saw no credential helper and authenticated remote request")
	}
	if count := f.escalationCount(t, completed); count != 0 {
		t.Fatalf("credentialed dispatch escalations=%d", count)
	}
	engineEnv := filepath.Join(f.evidence, "engine-environment")
	f.checkEnvironment(t, engineEnv)
	if err := os.Remove(engineEnv); err != nil {
		t.Fatal(err)
	}
	// Reject the same credential so Git would normally call erase. A faithful
	// absolute helper chain must supply get without forwarding the erase.
	write(t, actions, "", 0600)
	rejected.Store(true)
	task := f.task(t, "rejected credential")
	result = f.run(t, f.dispatch(task)...)
	if got := strings.Fields(string(read(t, actions))); !slices.Equal(got, []string{"get"}) {
		t.Errorf("rejected helper actions = %q, want only get", got)
	}
	f.assertAuthenticationRefusal(t, task, result)
	write(t, actions, "", 0600)
	rejected.Store(false)
	f.git(t, f.root, "config", "--global", "--unset-all", "credential.helper")
	task = f.task(t, "removed credential helper")
	f.assertAuthenticationRefusal(t, task, f.run(t, f.dispatch(task)...))
	if got := read(t, actions); len(got) != 0 {
		t.Fatal("credential helper was invoked after removal")
	}
}

func (f *fixture) installPrivateRemote(t *testing.T) (string, *atomic.Bool, *atomic.Int64) {
	t.Helper()
	const user = "fixture"
	secret := "opaque-fixture-" + strings.ReplaceAll(t.Name(), "/", "-")
	f.secrets = []string{secret, base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))}
	served := t.TempDir()
	bare := filepath.Join(served, "destination.git")
	f.git(t, f.root, "clone", "--bare", "-q", f.root, bare)
	f.git(t, bare, "update-server-info")
	files := http.FileServer(http.Dir(served))
	reject := new(atomic.Bool)
	authenticated := new(atomic.Int64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		username, password, ok := r.BasicAuth()
		if reject.Load() || !ok || username != user || password != secret {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authenticated.Add(1)
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ca := filepath.Join(f.home, "fixture-ca")
	write(t, ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})), 0600)
	f.git(t, f.root, "config", "--global", "http.sslCAInfo", ca)
	actions := filepath.Join(f.evidence, "helper-actions")
	write(t, actions, "", 0600)
	helper := filepath.Join(f.home, "fixture-helper")
	write(t, helper, `#!/bin/sh
set -eu
while IFS= read -r line; do :; done
printf '%s\n' "$1" >> `+shellQuote(actions)+`
if [ "$1" = get ]; then
  printf 'username=%s\npassword=%s\n' `+shellQuote(user)+` `+shellQuote(secret)+`
fi
`, 0700)
	f.git(t, f.root, "config", "--global", "credential.helper", helper)
	f.git(t, f.root, "remote", "add", "origin", server.URL+"/destination.git")
	return actions, reject, authenticated
}

func (f *fixture) assertAuthenticationRefusal(t *testing.T, task string, r *cliResult) {
	t.Helper()
	r.terminal(t, "escalated", 3, "confirmed", "escalate")
	// The dispatch command presents the classification on stdout and the
	// operator remedy in its exit diagnostic on stderr.
	var reason string
	for line := range strings.SplitSeq(r.out.String(), "\n") {
		if strings.HasPrefix(line, "external_effect=") {
			var scope string
			if _, err := fmt.Sscanf(line, "external_effect=EXTERNAL_EFFECT_CHECK_UNAVAILABLE scope=%q reason=%q", &scope, &reason); err != nil {
				t.Errorf("cannot read external-effect classification for task %s: %q (%v)", task, line, err)
			}
			break
		}
	}
	if reason != authenticationFailure {
		t.Errorf("task %s external-effect reason = %q, want %q", task, reason, authenticationFailure)
	}
	var diagnostic string
	stderr := "\n" + r.stderr.String()
	const exitError = "\nError: "
	if start := strings.LastIndex(stderr, exitError); start >= 0 {
		for line := range strings.SplitSeq(stderr[start+len(exitError):], "\n") {
			if strings.HasPrefix(line, "EXTERNAL_EFFECT_CHECK_UNAVAILABLE:") {
				diagnostic = line
				break
			}
		}
	}
	const remedy = "Configure a credential helper for this remote in the operator's global or system Git configuration and verify that it can read the remote noninteractively."
	if !strings.Contains(diagnostic, `Cannot read remote "origin" (fetch URL #1). `+remedy) {
		t.Errorf("task %s dispatch diagnostic lacks remote identity and operator remedy: %q", task, diagnostic)
	}
	if count := f.escalationCount(t, task); count != 1 || f.policy(t, task).Status != "escalated" {
		t.Fatalf("authentication refusal did not settle as one confirmed escalation (count=%d)", count)
	}
	assertAbsent(t, filepath.Join(f.evidence, "engine-environment"))
}

func (f *fixture) escalationCount(t *testing.T, task string) int {
	t.Helper()
	var history struct {
		Success bool
		TaskID  string `json:"task_id"`
		History []struct {
			Status string `json:"new_status"`
		}
	}
	f.json(t, &history, "tasks", "list_status_history", "--task-id", task)
	if !history.Success || history.TaskID != task || len(history.History) == 0 {
		t.Fatalf("missing status history for task %s: %+v", task, history)
	}
	count := 0
	for _, row := range history.History {
		if row.Status == "escalated" {
			count++
		}
	}
	return count
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path) // #nosec G703 -- reads fixture artifacts beneath the test's temporary directories.
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) { // #nosec G703 -- probes fixture paths beneath the test's temporary directories.
		t.Fatalf("expected %s to be absent: %v", path, err)
	}
}

func (f *fixture) checkSecret(t *testing.T, label string, raw []byte) {
	t.Helper()
	for _, secret := range f.secrets {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("sentinel credential disclosed in %s", label)
		}
	}
}

func (f *fixture) checkEnvironment(t *testing.T, path string) {
	t.Helper()
	raw := read(t, path)
	f.checkSecret(t, "engine environment", raw)
	for line := range strings.SplitSeq(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "export HOME="); ok && strings.Trim(value, "\"'") == f.home {
			return
		}
	}
	t.Fatal("exported engine environment does not contain the fixture HOME")
}

func (f *fixture) scanEvidence(t *testing.T) {
	t.Helper()
	files := 0
	for _, root := range []string{f.evidence, f.runtime, filepath.Join(f.root, storepaths.DirName), filepath.Join(f.home, storepaths.DirName)} {
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() {
				f.checkSecret(t, "retained "+filepath.Base(path), read(t, path))
				files++
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	}
	if files == 0 {
		t.Error("sentinel scan found no fixture artifacts")
	}
	t.Logf("scanned %d retained files plus CLI streams and engine environment for literal and Basic credentials", files)
}
