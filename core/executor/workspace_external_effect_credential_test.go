package executor

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// privateEffectRemote serves a bare repository over HTTPS behind Basic
// authentication. The credential is a fixture literal; nothing real is read.
type privateEffectRemote struct {
	url, ca string
	mu      sync.Mutex
	paths   []string
}

func newPrivateEffectRemote(t *testing.T, source string) *privateEffectRemote {
	t.Helper()
	served := t.TempDir()
	baselineGit(t, "", "clone", "-q", "--bare", source, filepath.Join(served, "destination.git"))
	baselineGit(t, filepath.Join(served, "destination.git"), "update-server-info")
	remote := &privateEffectRemote{}
	files := http.FileServer(http.Dir(served))
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "fixture-user" || password != "fixture-password" {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		remote.mu.Lock()
		remote.paths = append(remote.paths, r.Method+" "+r.URL.Path)
		remote.mu.Unlock()
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	remote.url = server.URL + "/destination.git"
	remote.ca = filepath.Join(t.TempDir(), "ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	baselineWrite(t, remote.ca, certificate, 0600)
	return remote
}

// operatorConfig selects an operator-level Git configuration that trusts the
// fixture certificate and, when helper is set, answers its credential request.
func (r *privateEffectRemote) operatorConfig(t *testing.T, helper bool) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "helper.log")
	config := "[http]\n\tsslCAInfo = " + r.ca + "\n[credential]\n\thelper =\n"
	if helper {
		script := filepath.Join(dir, "helper")
		body := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> '" + log + "'\n[ \"$1\" = get ] && printf 'username=fixture-user\\npassword=fixture-password\\n'\nexit 0\n"
		baselineWrite(t, script, []byte(body), 0700)
		config += "\thelper = " + script + "\n"
	}
	path := filepath.Join(dir, "gitconfig")
	baselineWrite(t, path, []byte(config), 0600)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", path)
	return log
}

// The host's advertisement read authenticates with the operator's
// own configured credential, so a private destination has a readable baseline.
func TestEffectSnapshotReadsPrivateDestinationWithOperatorCredential(t *testing.T) {
	source := baselineSource(t)
	remote := newPrivateEffectRemote(t, source)
	baselineGit(t, source, "remote", "add", "origin", remote.url)
	log := remote.operatorConfig(t, true)

	snapshot, err := newEffectSnapshot(context.Background(), source, effectOptions(context.Background()))
	if err != nil {
		t.Fatalf("baseline of a private destination: %v", err)
	}
	defer snapshot.close()
	head := baselineGit(t, source, "rev-parse", "HEAD")
	branch := baselineGit(t, source, "symbolic-ref", "HEAD")
	if got := snapshot.refs[remote.url][branch]; got != head {
		t.Fatalf("observed %s at %q, want %s", branch, got, head)
	}
	logs, err := os.OpenRoot(filepath.Dir(log))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logs.Close() }() // Root close is cleanup; the helper-log read is checked below.
	asked, err := logs.ReadFile(filepath.Base(log))
	if err != nil || !strings.Contains(string(asked), "get\n") {
		t.Fatalf("operator credential helper was not asked: %q %v", asked, err)
	}
	// Reading the advertisement never becomes a fetch.
	remote.mu.Lock()
	defer remote.mu.Unlock()
	for _, path := range remote.paths {
		if strings.Contains(path, "/objects/") || strings.HasPrefix(path, "POST ") {
			t.Fatalf("observer requested %q", path)
		}
	}
}

// Without a configured credential the read still refuses, without prompting.
func TestEffectSnapshotRefusesPrivateDestinationWithoutCredential(t *testing.T) {
	source := baselineSource(t)
	remote := newPrivateEffectRemote(t, source)
	baselineGit(t, source, "remote", "add", "origin", remote.url)
	remote.operatorConfig(t, false)
	snapshot, err := newEffectSnapshot(context.Background(), source, effectOptions(context.Background()))
	if err == nil {
		snapshot.close()
		t.Fatal("baseline accepted an unreadable private destination")
	}
}

// What authenticates and routes the read is part of the pinned configuration:
// changing it between baseline and postcheck is a configuration change.
func TestEffectDestinationFingerprintCoversCredentialAndTransportConfig(t *testing.T) {
	source := baselineSource(t)
	baselineGit(t, source, "remote", "add", "origin", "https://example.invalid/destination.git")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := func() string {
		digest, _, err := effectDestinations(context.Background(), git, source)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	before := fingerprint()
	for _, setting := range [][2]string{{"credential.helper", "store"}, {"credential.https://example.invalid.username", "someone"}, {"http.proxy", "http://127.0.0.1:9"}, {"http.https://example.invalid.sslVerify", "false"}} {
		baselineGit(t, source, "config", setting[0], setting[1])
		after := fingerprint()
		if after == before {
			t.Errorf("%s did not change the destination fingerprint", setting[0])
		}
		before = after
	}
}
