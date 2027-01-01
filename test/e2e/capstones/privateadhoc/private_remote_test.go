//go:build darwin || linux

package privateadhoc

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"errors"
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

func privateRemote(t *testing.T, binary string) {
	f := newFixture(t, binary)
	actions, rejected, requests := f.installPrivateRemote(t)
	t.Cleanup(func() { f.scanEvidence(t) })

	// Prove the source destination and helper are live before checking that
	// dispatch never consults either, even with rejected or missing credentials.
	f.git(t, f.root, "ls-remote", "--exit-code", "origin", "HEAD")
	if requests.Swap(0) == 0 || !slices.Contains(strings.Fields(string(read(t, actions))), "get") {
		t.Fatal("source control did not exercise the helper and authenticated remote")
	}
	write(t, actions, "", 0600)
	for _, name := range []string{"valid credential", "rejected credential", "removed credential helper"} {
		rejected.Store(name == "rejected credential")
		if name == "removed credential helper" {
			f.git(t, f.root, "config", "--global", "--unset-all", "credential.helper")
		}
		task := f.task(t, name)
		result := f.run(t, f.dispatch(task)...)
		f.complete(t, task, result)
		if result.stderr.Len() == 0 {
			t.Fatalf("%s produced no stderr to check at DEBUG level", name)
		}
		if requests.Load() != 0 || len(read(t, actions)) != 0 {
			t.Fatalf("%s dispatch contacted the source remote or helper", name)
		}
		if count := f.escalationCount(t, task); count != 0 {
			t.Fatalf("%s dispatch escalations=%d", name, count)
		}
		engineEnv := filepath.Join(f.evidence, "engine-environment")
		f.checkEnvironment(t, engineEnv)
		if err := os.Remove(engineEnv); err != nil {
			t.Fatal(err)
		}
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
	requests := new(atomic.Int64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		username, password, ok := r.BasicAuth()
		if reject.Load() || !ok || username != user || password != secret {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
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
	return actions, reject, requests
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
