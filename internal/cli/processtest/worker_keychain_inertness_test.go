package processtest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/worker/workerscope"
)

func TestPlainHostIgnoresWorkerTestEnvironment(t *testing.T) {
	host := buildPlainRecordingHost(t)
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "localhost"
	}
	wantID := workerscope.ProductionStablePrefix + hostname
	var backendCalls []string
	for _, marked := range []bool{false, true} {
		root, home := t.TempDir(), t.TempDir()
		for _, args := range [][]string{
			{"init", "-q"},
			{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-qm", "fixture"},
		} {
			git := exec.CommandContext(t.Context(), "git", args...)
			git.Dir = root
			git.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
			if out, err := git.CombinedOutput(); err != nil {
				t.Fatalf("initialize fixture repository: %v\n%s", err, out)
			}
		}
		provider := filepath.Join(home, ".weft", "plugins", "remote-worker")
		if err := os.MkdirAll(provider, 0700); err != nil {
			t.Fatal(err)
		}
		buildRecordingProvider(t, provider)
		if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		mustAuthWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), "executors:\n  - name: claude\n    adapter: claude\n    max_concurrent: 1\n")
		receipt, record := filepath.Join(root, "receipt"), filepath.Join(root, "keyring")
		runtime := t.TempDir()
		if err := os.Chmod(runtime, 0700); err != nil {
			t.Fatal(err)
		}
		mustAuthWrite(t, receipt, "")
		command := exec.CommandContext(t.Context(), host, "worker", "register", "--tenant", "recording-tenant")
		command.Dir = root
		// Use only the local provider and an isolated HOME/runtime. The
		// recording overlay has already excluded every native keychain call.
		command.Env = []string{
			"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"),
			"HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + t.TempDir(),
			"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"WEFT_HOME=" + filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR=" + runtime,
			"WEFT_BUNDLED_PLUGIN_CACHE=" + t.TempDir(), "WEFT_NO_KEYCHAIN=1",
			"WEFT_WORKER_STDOUT=on", "WEFT_RECORDING_KEYRING=" + record,
		}
		if marked {
			command.Env = append(command.Env, workerscope.ScopeEnv+"="+strings.Repeat("a", 32), workerscope.GuardEnv+"="+receipt)
		}
		output, err := command.Output()
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				t.Fatalf("plain registration (marked=%t): %v\n%s", marked, err, exit.Stderr)
			}
			t.Fatal(err)
		}
		var credential struct {
			WorkerID string `json:"worker_id"`
		}
		if err := json.Unmarshal(output, &credential); err != nil || credential.WorkerID != wantID {
			t.Fatalf("plain registration (marked=%t): worker id %q, want %q, decode: %v", marked, credential.WorkerID, wantID, err)
		}
		raw, err := os.ReadFile(record)
		if err != nil {
			t.Fatalf("recorded backend (marked=%t): %v", marked, err)
		}
		calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
		const probe = "weft-worker/weft-probe/keychain\n"
		if !strings.Contains(string(raw), "Set "+probe+"Get "+probe+"Delete "+probe) ||
			!strings.Contains(string(raw), "Set weft-worker/"+wantID+"\n") ||
			strings.Contains(string(raw), "Delete weft-worker/"+wantID+"\n") {
			t.Fatalf("registration did not keep the probe separate from the credential: %v", calls)
		}
		if marked && !reflect.DeepEqual(calls, backendCalls) {
			t.Fatalf("environment changed keychain operations: before %v, after %v", backendCalls, calls)
		}
		backendCalls = calls
		if raw, err := os.ReadFile(receipt); err != nil || len(raw) != 0 {
			t.Fatalf("plain host wrote the test receipt: %q, %v", raw, err)
		}
	}
}

func buildRecordingProvider(t *testing.T, dir string) {
	t.Helper()
	const source = "./internal/cli/testdata/root_scoped_plugin"
	compiled, err := cliartifact.BuildArtifact(t.Context(), source, []string{"build", "-tags=weft_test_host"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	recordWorkerProofMetadata(t, compiled, true, false)
	raw, err := os.ReadFile(compiled)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "registration-probe"), raw, 0700); err != nil { // #nosec G703 -- dir is this test's own t.TempDir fixture root, not external input.
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(cliartifact.RepositoryPath(source + "/plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	mustAuthWrite(t, filepath.Join(dir, "plugin.yaml"), string(manifest))
	control, err := json.Marshal(map[string]string{"events_path": filepath.Join(dir, "events.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	mustAuthWrite(t, filepath.Join(dir, "probe.json"), string(control))
}

const recordingKeyringMarker = "worker-keychain-recording-overlay-v1"

func buildPlainRecordingHost(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	replacement := filepath.Join(dir, "recording.go")
	mustAuthWrite(t, replacement, recordingKeyringSource)
	overlay := filepath.Join(dir, "overlay.json")
	leaf := cliartifact.RepositoryPath("internal/worker/credential_keyring_system.go")
	config, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{leaf: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	mustAuthWrite(t, overlay, string(config))
	binary := filepath.Join(dir, "weft")
	// Build the real main package without invoking the tagged host build
	// path. The overlay replaces exactly the raw native adapter above.
	stamp := "-X wefthq.dev/weft/internal/worker.recordingKeyringMarker=" + recordingKeyringMarker
	build := cliartifact.OwnedGoCommand(t, t.Context(), "build", "-buildvcs=false", "-overlay", overlay, "-ldflags", stamp, "-o", binary, ".")
	build.Dir = filepath.Join(cliartifact.RepositoryPath("."), "cmd", "weft")
	build.Env = append(cliartifact.CompilerEnvironment(), "GOFLAGS=", "GOENV=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build recording host: %v\n%s", err, output)
	}
	recordWorkerProofMetadata(t, binary, false, true)
	return binary
}

func recordWorkerProofMetadata(t *testing.T, binary string, tagged, recording bool) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "go", "version", "-m", binary).CombinedOutput()
	if err != nil {
		t.Fatalf("inspect proof executable: %v\n%s", err, out)
	}
	metadata := string(out)
	if strings.Contains(metadata, "github.com/zalando/go-keyring") ||
		strings.Contains(metadata, "\tbuild\t-tags=weft_test_host") != tagged {
		t.Fatalf("unexpected worker proof artifact composition:\n%s", metadata)
	}
	if recording {
		image, err := os.ReadFile(binary)
		if err != nil || !bytes.Contains(image, []byte(recordingKeyringMarker)) ||
			!strings.Contains(metadata, "recordingKeyringMarker="+recordingKeyringMarker) {
			t.Fatalf("recording leaf absent from plain host: %v\n%s", err, metadata)
		}
	}
	t.Logf("verified worker proof artifact before execution:\n%s", metadata)
}

const recordingKeyringSource = `package worker

import (
	"errors"
	"fmt"
	"os"
)

var recordingKeyringMarker = "unstamped"
var recordingItems = map[string]string{}

type recordingKeyring struct{}

func newSystemKeyring() keyringPort { return recordingKeyring{} }

func recordCall(op, service, account string) (err error) {
	path := os.Getenv("WEFT_RECORDING_KEYRING")
	if path == "" {
		return errors.New(recordingKeyringMarker + ": missing recording path")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s %s/%s\n", op, service, account)
	return errors.Join(err, f.Close())
}

func (recordingKeyring) set(service, account, secret string) error {
	if err := recordCall("Set", service, account); err != nil {
		return err
	}
	recordingItems[service+"/"+account] = secret
	return nil
}

func (recordingKeyring) get(service, account string) (string, error) {
	if err := recordCall("Get", service, account); err != nil {
		return "", err
	}
	value, ok := recordingItems[service+"/"+account]
	if !ok {
		return "", errKeyringNotFound
	}
	return value, nil
}

func (recordingKeyring) delete(service, account string) error {
	if err := recordCall("Delete", service, account); err != nil {
		return err
	}
	delete(recordingItems, service+"/"+account)
	return nil
}
`
