package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const issuerFixtureID = "fixture-provider"

// TestMain already owns runtimeenv. The wrapper explicitly preserves its marker
// for this test-only provider process before the test executable's TestMain.
func TestIssuerContextProviderProcess(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "issuer-provider" {
		return
	}
	if err := serveIssuerFixture(); err != nil {
		os.Exit(23)
	}
	os.Exit(0)
}

func serveIssuerFixture() error {
	trace := os.Getenv("ISSUER_FIXTURE_TRACE")
	mode := os.Getenv("ISSUER_FIXTURE_MODE")
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	marker := base64.RawURLEncoding.EncodeToString(secret[:])
	if err := writeIssuerFixtureFile(trace+".secret", []byte(marker), 0600); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(os.Stderr, marker); err != nil {
		return err
	}
	if mode == "startup-fail" {
		return errors.New("fixture startup refusal")
	}
	launch, err := daemonproto.DecodeAdhocLaunchBootstrap(json.RawMessage(os.Getenv(daemonproto.AdhocReferenceBootstrapEnv)))
	if err != nil {
		return err
	}
	root := os.Getenv("WEFT_PROJECT_ROOT")
	if mode == "wrong-root" {
		root = filepath.Join(root, "different")
	}
	scope := daemonproto.AdhocAttachmentScope{Audience: issuerFixtureID, ProviderNamespace: "fixture-namespace", StoreID: "fixture-store", ProviderPartition: "fixture-partition", SourceRoot: root}
	incarnation := marker
	state := daemonproto.NewAdhocIssuerAttachments(launch, incarnation, scope)
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	for {
		raw, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var request wire.Request
		if err = json.Unmarshal(raw, &request); err != nil {
			return err
		}
		if request.Type == wire.TypeInit {
			if err = writer.WriteFrame(wire.InitResponse{Type: wire.TypeInitResponse, Name: issuerFixtureID, Version: "1.0.0", ProtocolVersion: wire.ProtocolVersion, Components: []string{"daemon"}}); err != nil {
				return err
			}
			continue
		}
		if request.Type == wire.TypeShutdown {
			_, err = fmt.Fprintln(os.Stderr, marker)
			return err
		}
		if mode == "pretrust" {
			if err := appendIssuerFixtureMethod(trace, request.Method); err != nil {
				return err
			}
		}
		if err = writer.WriteFrame(wire.Progress{Type: wire.TypeProgress, RequestID: request.RequestID, Message: marker}); err != nil {
			return err
		}
		result, callErr := issuerFixtureCall(request, state, scope, incarnation, trace, mode)
		response := wire.Response{Type: wire.TypeResponse, RequestID: request.RequestID, Result: result}
		if callErr != nil {
			var typed *wire.ProtocolError
			if errors.As(callErr, &typed) {
				response.Error = typed
			} else {
				response.Error = &wire.ProtocolError{Code: "CONFLICT", Message: marker}
			}
		}
		if err = writer.WriteFrame(response); err != nil {
			return err
		}
		// Uncorrelated late progress exercises the fallback path after the reply.
		if err = writer.WriteFrame(wire.Progress{Type: wire.TypeProgress, RequestID: "retired-call", Message: marker}); err != nil {
			return err
		}
	}
}

func issuerFixtureCall(request wire.Request, state *daemonproto.AdhocIssuerAttachments, scope daemonproto.AdhocAttachmentScope, incarnation, trace, mode string) (json.RawMessage, error) {
	if mode == "pretrust" && request.Method != daemonproto.MethodTaskAdhocContract {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	if request.Method == daemonproto.MethodTaskAdhocContract {
		if mode == "contract-timeout" {
			if err := writeIssuerFixtureFile(trace+".deadline", []byte(request.Deadline), 0600); err != nil {
				return nil, err
			}
			private := "token=synthetic_issuer_private_marker " + scope.SourceRoot
			return nil, &wire.ProtocolError{Code: wire.ProtocolCodeTimeout, Message: private, Details: map[string]any{"private": private}}
		}
		if mode == "no-contract" {
			return nil, daemonproto.ErrorWithKind("METHOD_NOT_FOUND", "fixture does not serve ad hoc v2 contract", "method_not_found")
		}
		if mode == "contract-hold" {
			if err := writeIssuerFixtureFile(trace+".waiting", []byte("ready"), 0600); err != nil {
				return nil, err
			}
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
		wait:
			for {
				select {
				case <-deadline.C:
					return nil, errors.New("fixture barrier timed out")
				case <-tick.C:
					if _, err := readIssuerFixtureFile(trace + ".proceed"); err == nil {
						break wait
					}
				}
			}
		}
		if mode == "bad-contract" {
			return json.RawMessage(`{"version":1}`), nil
		}
		return json.Marshal(daemonproto.NewAdhocContractResult(scope, incarnation))
	}
	if request.Method == daemonproto.MethodTaskAdhocAttach {
		attachment, err := daemonproto.DecodeAdhocIssuerAttachment(request.Params)
		if err != nil {
			return nil, err
		}
		trusted, err := readIssuerFixtureFile(trace + ".allowlist")
		if err != nil {
			return nil, errors.New("operator trust required")
		}
		public, err := json.Marshal(plugin.AdhocIssuerContext{Version: 1, AdhocAttachmentScope: attachment.Claims.AdhocAttachmentScope, IssuerContext: attachment.Claims.IssuerContext})
		if err != nil || !bytes.Equal(bytes.TrimSpace(trusted), public) {
			return nil, errors.New("operator trust mismatch")
		}
		ack, err := state.Attach(attachment)
		if err != nil {
			return nil, err
		}
		if err = writeIssuerFixtureFile(trace+".attachment", request.Params, 0600); err != nil {
			return nil, err
		}
		return json.Marshal(ack)
	}
	return json.RawMessage(`{}`), nil
}

func appendIssuerFixtureMethod(trace, method string) (err error) {
	root, err := os.OpenRoot(filepath.Dir(trace))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, err := root.OpenFile(filepath.Base(trace)+".methods", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(file, method)
	return errors.Join(err, file.Close())
}

type issuerProcessFixture struct {
	inputs            fixtureInputs
	explicit          bool
	root, trace, host string
	cfg               adhoclease.Config
	grant             adhoclease.Grant
	privateReferences [][]byte
}

func newIssuerProcessFixture(t *testing.T, mode string, enroll bool, supplied ...fixtureInputs) issuerProcessFixture {
	t.Helper()
	var inputs fixtureInputs
	setenv := t.Setenv
	if len(supplied) > 0 {
		inputs = fixtureInputs{(enrollmenttest.Inputs{Inputs: supplied[0].Inputs}).Clone().Inputs}
		setenv = func(k, v string) { inputs = fixtureEnvironment(inputs, k, v) }
	}
	home := t.TempDir()
	setenv("HOME", home)
	setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cold-cache"))
	setenv("WEFT_DB", "")
	setenv("WEFT_LOG_LEVEL", "DEBUG")
	authorityRoot := t.TempDir()
	if err := os.Chmod(authorityRoot, 0700); err != nil {
		t.Fatal(err)
	}
	setenv(runtimepath.AuthorityEnv, authorityRoot)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The fixture is an initialized project; mark it so run state resolves here.
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "provider")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".weft", "plugins", issuerFixtureID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	script := "#!/bin/sh\nexport GO_WEFT_TEST_ISOLATED=1\nexport ISSUER_FIXTURE_TRACE=" + quote(trace) + "\nexport ISSUER_FIXTURE_MODE=" + quote(mode) + "\nexec " + quote(self) + " -test.run=^TestIssuerContextProviderProcess$ -- issuer-provider\n"
	if err = writeIssuerFixtureFile(filepath.Join(dir, "provider"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "name: " + issuerFixtureID + "\nversion: 1.0.0\ntransport: stdio\nbinary: provider\ndependencies:\n  - name: unrelated\n    version: 1.0.0\ncomponents:\n  daemon:\n    enabled: true\n    config:\n      adhoc_issuer_inspection: verification-only-v1\n"
	if err = writeIssuerFixtureFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	// Disabled storage plus a deliberately unusable unrelated owner prove the
	// operation is independent of full App/storage and unrelated transport load.
	unrelated := filepath.Join(root, ".weft", "plugins", "unrelated")
	if err = os.Mkdir(unrelated, 0700); err != nil {
		t.Fatal(err)
	}
	if err = writeIssuerFixtureFile(filepath.Join(unrelated, "plugin.yaml"), []byte("name: unrelated\nversion: 1.0.0\ntransport: stdio\nbinary: absent\ncomponents:\n  storage:\n    enabled: true\n  meta:\n    enabled: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = writeIssuerFixtureFile(filepath.Join(root, ".weft", "config.yaml"), []byte("plugins_disabled: [weft-local]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, source, _, _ := runtime.Caller(0)
	f := issuerProcessFixture{root: root, trace: trace, host: filepath.Clean(filepath.Join(filepath.Dir(source), "../..", "weft"))}
	getenv := os.Getenv
	if len(supplied) > 0 {
		getenv = inputs.Getenv
		f.inputs = inputs
		f.explicit = true
	}
	if binary := getenv("GO_WEFT_ISSUER_TEST_BINARY"); binary != "" {
		f.host = binary
	}
	if !enroll {
		return f
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	journal := admissionstore.New(path)
	if err = journal.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	paths := runtimepath.Inputs{}
	if len(supplied) > 0 {
		paths = inputs.Inputs
	} else {
		paths = runtimepath.Capture()
	}
	layout, err := paths.Layout()
	if err != nil {
		t.Fatal(err)
	}
	f.cfg, err = journal.AdhocConfig(t.Context(), layout, paths)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := adhoclease.Open(t.Context(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = authority.RotateReferenceIssuer(t.Context()); err != nil {
		t.Fatal(err)
	}
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "issuer-export-fixture", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "export-fixture-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := authority.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: root, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	f.grant = grant
	f.privateReferences = [][]byte{[]byte(grant.Run.Lease.Token), []byte(grant.OwnerID)}
	if err = authority.Close(); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f issuerProcessFixture) command(t *testing.T, id string) ([]byte, []byte, error) {
	t.Helper()
	return f.commandArgs(t, "adhoc", "issuer-context", "--plugin", id, "--root", f.root, "--json", "--verbose")
}

func (f issuerProcessFixture) commandArgs(t *testing.T, args ...string) ([]byte, []byte, error) {
	t.Helper()
	var home string
	if f.explicit {
		home = f.inputs.Getenv("HOME")
	} else {
		home = os.Getenv("HOME")
	}
	roots := []string{f.root, home}
	if f.cfg.IssuerDirectory != "" {
		roots = append(roots, f.cfg.IssuerDirectory)
	}
	databases := []string{filepath.Join(f.root, ".weft", "daemon.db"), filepath.Join(f.root, ".weft", "sdlc.db")}
	before := issuerTreeSnapshot(t, roots, databases...)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	command := f.newCommand(ctx, args...)
	command.Dir = t.TempDir()
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if !reflect.DeepEqual(before, issuerTreeSnapshot(t, roots, databases...)) {
		t.Fatal("whole invocation changed files outside the exact native SQLite sidecar exception")
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

func TestIssuerContextProcessParityAndPrivateDiagnostics(t *testing.T) {
	f := newIssuerProcessFixture(t, "", true)
	witness := filepath.Join(f.cfg.IssuerDirectory, "witness.json")
	before, err := readIssuerFixtureFile(witness)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := f.command(t, issuerFixtureID)
	if err != nil {
		t.Fatalf("export failed: %v", err)
	}
	secret, err := readIssuerFixtureFile(f.trace + ".secret")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stderr, secret) {
		t.Fatal("provider-only startup/progress secret escaped")
	}
	if len(stderr) != 0 {
		t.Fatal("startup/progress/DEBUG diagnostics escaped")
	}
	if bytes.Contains(stdout, secret) {
		t.Fatal("provider secret escaped")
	}
	homeRoot, err := os.OpenRoot(os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	_, cacheErr := homeRoot.Stat("cold-cache")
	if err = homeRoot.Close(); err != nil {
		t.Fatal(err)
	}
	if !os.IsNotExist(cacheErr) {
		t.Fatal("export materialized cold cache")
	}
	var value plugin.AdhocIssuerContext
	if err = json.Unmarshal(stdout, &value); err != nil {
		t.Fatal(err)
	}
	assertIssuerSecretsAbsent(t, stdout, stderr, f.privateReferences...)
	entries, err := os.ReadDir(f.cfg.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".key") {
			continue
		}
		private, err := readIssuerFixtureFile(filepath.Join(f.cfg.IssuerDirectory, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		assertIssuerSecretsAbsent(t, stdout, stderr, private, private[:32])
	}
	assertIssuerOutputKeys(t, stdout)
	if err = f.attach(t); err == nil {
		t.Fatal("provider learned trust from an unprovisioned attachment")
	}
	if err = writeIssuerFixtureFile(f.trace+".allowlist", stdout, 0600); err != nil {
		t.Fatal(err)
	}
	if err = f.attach(t); err != nil {
		t.Fatal("provisioned attachment refused")
	}
	raw, err := readIssuerFixtureFile(f.trace + ".attachment")
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := daemonproto.DecodeAdhocIssuerAttachment(raw)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(plugin.AdhocIssuerContext{Version: 1, AdhocAttachmentScope: attachment.Claims.AdhocAttachmentScope, IssuerContext: attachment.Claims.IssuerContext})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(stdout), expected) {
		t.Fatal("command bytes differ from host-attached issuer context and scope")
	}
	after, err := readIssuerFixtureFile(witness)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("export/attachment changed witness")
	}
}

func (f issuerProcessFixture) normalRouter(t *testing.T) *plugin.ComponentRouter {
	t.Helper()
	discovered, err := plugin.Discover(f.root, true)
	if err != nil {
		t.Fatal(err)
	}
	var selected plugin.DiscoveredPlugin
	for _, dp := range discovered {
		if dp.Manifest.Name == issuerFixtureID {
			selected = dp
		}
	}
	selected.Env = map[string]string{"WEFT_PROJECT_ROOT": f.root, plugin.AdhocIssuerInspectionEnv: ""}
	pm := plugin.NewPluginManager()
	if err = pm.LoadSubset([]plugin.DiscoveredPlugin{selected}, discovered); err != nil {
		t.Fatal(err)
	}
	owner, _ := pm.GetPlugin(issuerFixtureID)
	owner.Transport.(interface{ EnablePrivateDiagnostics() }).EnablePrivateDiagnostics()
	if err = plugin.ApplyAdhocReferenceEnvironment(t.Context(), pm, f.root); err != nil {
		t.Fatal(err)
	}
	if _, err = pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pm.Close(); err != nil {
			t.Error(err)
		}
	})
	return plugin.NewComponentRouter(pm)
}

func (f issuerProcessFixture) attach(t *testing.T) error {
	t.Helper()
	router := f.normalRouter(t)
	authority, err := adhoclease.Open(t.Context(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := authority.Close(); err != nil {
			t.Error(err)
		}
	}()
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		response, err := router.RouteDaemon(plugin.WithPrivateDiagnostics(ctx), &plugin.Request{Type: plugin.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: "attachment-proof"})
		if err != nil {
			return nil, err
		}
		return hostproto.DecodeDaemonResponse(method, response)
	}
	call := router.AdhocAuthorityCall(authority, f.root, invoke)
	scope := daemonproto.AdhocAttachmentScope{Audience: issuerFixtureID, ProviderNamespace: "fixture-namespace", StoreID: "fixture-store", ProviderPartition: "fixture-partition", SourceRoot: f.root}
	raw, err := json.Marshal(daemonproto.AdhocScopeParams{Version: 2, TaskRef: "subject", ExpectedScope: scope})
	if err != nil {
		t.Fatal(err)
	}
	_, err = call(t.Context(), daemonproto.MethodTaskAdhocScope, raw)
	return err
}

func TestIssuerContextProcessRefusals(t *testing.T) {
	for _, item := range []struct {
		mode, id, kind string
		enroll         bool
	}{{"", "unknown", "adhoc_issuer_context_plugin_unknown", true}, {"", issuerFixtureID, "adhoc_issuer_context_missing", false}, {"startup-fail", issuerFixtureID, "adhoc_issuer_context_unavailable", true}, {"bad-contract", issuerFixtureID, "adhoc_issuer_context_unsupported", true}, {"no-contract", issuerFixtureID, "adhoc_issuer_context_unsupported", true}, {"wrong-root", issuerFixtureID, "adhoc_reference_scope_mismatch", true}} {
		name := item.kind
		if item.mode == "no-contract" {
			name += "/missing-method"
		}
		t.Run(name, func(t *testing.T) {
			f := newIssuerProcessFixture(t, item.mode, item.enroll)
			out, diagnostic, err := f.command(t, item.id)
			if err == nil || len(out) != 0 {
				t.Fatal("refusal emitted success")
			}
			var envelope struct {
				Error wire.ProtocolError `json:"error"`
			}
			decoder := json.NewDecoder(bytes.NewReader(diagnostic))
			if err = decoder.Decode(&envelope); err != nil {
				t.Fatal("refusal is not one object")
			}
			if err = decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
				t.Fatal("extra startup/progress/error output")
			}
			if envelope.Error.ErrorKind() != item.kind {
				t.Fatalf("kind %s want %s", envelope.Error.ErrorKind(), item.kind)
			}
			if secret, err := readIssuerFixtureFile(f.trace + ".secret"); err == nil && bytes.Contains(diagnostic, secret) {
				t.Fatal("provider secret escaped refusal")
			}
		})
	}
}

func assertIssuerSecretsAbsent(t *testing.T, stdout, stderr []byte, secrets ...[]byte) {
	t.Helper()
	for _, secret := range secrets {
		forms := [][]byte{secret, []byte(hex.EncodeToString(secret))}
		for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			forms = append(forms, []byte(encoding.EncodeToString(secret)))
		}
		numbers := make([]int, len(secret))
		for i, b := range secret {
			numbers[i] = int(b)
		}
		array, err := json.Marshal(numbers)
		if err != nil {
			t.Fatal(err)
		}
		forms = append(forms, array)
		for _, form := range forms {
			if bytes.Contains(stdout, form) || bytes.Contains(stderr, form) {
				t.Fatal("issuer private key encoding escaped")
			}
		}
	}
}

func assertIssuerOutputKeys(t *testing.T, raw []byte) {
	t.Helper()
	object := func(raw []byte, keys ...string) map[string]json.RawMessage {
		var value map[string]json.RawMessage
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		if len(value) != len(keys) {
			t.Fatal("closed output contains extra or missing keys")
		}
		for _, key := range keys {
			if _, ok := value[key]; !ok {
				t.Fatal("missing closed-contract key", key)
			}
		}
		return value
	}
	out := object(raw, "version", "audience", "provider_namespace", "store_id", "provider_partition", "source_root", "issuer_context")
	inner := object(out["issuer_context"], "version", "audience", "clock_skew_ns", "keys")
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(inner["keys"], &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 {
		t.Fatal("export did not select exactly one current key")
	}
	for _, key := range keys {
		object(key, "issuer_id", "issuer_epoch", "audience", "public_key", "history_only")
	}
}

func writeIssuerFixtureFile(path string, data []byte, mode os.FileMode) (err error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

func readIssuerFixtureFile(p string) ([]byte, error) { return enrollmenttest.ReadFixtureFile(p) }

func (f issuerProcessFixture) newCommand(ctx context.Context, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, f.host, args...)
	if f.explicit {
		command.Env = f.inputs.Environ()
	} else {
		command.Env = os.Environ()
	}
	return command
}
