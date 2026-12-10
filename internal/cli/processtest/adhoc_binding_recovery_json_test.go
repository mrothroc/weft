//go:build darwin || linux

package processtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/testutil/adhocpolicy"
)

func TestBindingRecoveryJSONOwnerChild(t *testing.T) {
	root := os.Getenv("FIXTURE_RECOVERY_JSON_ROOT")
	if root == "" {
		return
	}
	cfg := enrollmentConfig(t, root)
	store, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	admission, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{
		Scope: "fixture", Kind: "enqueue", Key: "lost", Digest: "fixture", Placement: "adhoc", FrozenRequest: []byte(`{}`),
	}, func() string { return "lost-run" })
	if err != nil {
		t.Fatal(err)
	}
	run, err := journal.Stamp(t.Context(), admission, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := store.Acquire(t.Context(), adhoclease.GrantRequest{Admission: run, SourceRoot: root, TaskRef: "task", TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	binding, err := store.RequestTaskBinding(t.Context(), grant, "owner", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	provider := adhocpolicy.New(daemonproto.AdhocAttachmentScope{
		Audience: "owner", ProviderNamespace: "ns", StoreID: "store",
		ProviderPartition: "partition", SourceRoot: root,
	}, nil)
	refusal := daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
	adapter := taskcoord.Adapter{Authority: store, Grant: grant, Binding: binding,
		Call: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			switch method {
			case daemonproto.MethodTaskAdhocContract:
				return provider.Call(ctx, method, raw)
			case daemonproto.MethodTaskAdhocScope:
				return nil, refusal
			default:
				t.Fatalf("scope refusal sent unexpected request %q", method)
				return nil, nil
			}
		},
	}
	command, err := adapter.Request("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Execute(t.Context(), command); !errors.Is(err, refusal) {
		t.Fatalf("wanted scope refusal before reservation: %v", err)
	}
	if err := errors.Join(store.RequestRevocation(t.Context(), grant),
		adapter.UnlockTask(t.Context(), "task", binding.ActorID), store.Fence(t.Context(), grant)); err != nil {
		t.Fatal(err)
	}
}

func TestAdhocBindingRecoveryJSON(t *testing.T) {
	f := newEnrollmentFixture(t)
	cliFixtureGit(t, f.root, "init")
	cfg := f.seed(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	owner := exec.CommandContext(t.Context(), executable, "-test.run=^TestBindingRecoveryJSONOwnerChild$")
	owner.Env = append(os.Environ(), "FIXTURE_RECOVERY_JSON_ROOT="+f.root)
	if out, err := owner.CombinedOutput(); err != nil {
		t.Fatalf("failed to create retained binding: %v\n%s", err, out)
	}
	reader, err := adhoclease.OpenExistingIssuer(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	list, err := reader.RetainedBindings(t.Context(), f.root)
	if err = errors.Join(err, reader.Close()); err != nil || len(list) != 1 {
		t.Fatalf("could not read interrupted binding: %v", err)
	}
	row := list[0]
	child := enrollmentChild(t, "enroll-cli", "adhoc", "recover-binding", row.ID, "--root", f.root,
		"--expected-record", row.Digest, "--reason", "retire interrupted binding", "--json")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err = child.Run()
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		if err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "binding recovery refused: owning run liveness is unproven") ||
			strings.Contains(stderr.String(), "later change") {
			t.Fatalf("unattested binding was not held: exit=%v stderr=%s", err, &stderr)
		}
		t.Log("unattested binding refusal left stdout empty")
		return
	}
	if err != nil {
		t.Fatalf("recovery: %v\n%s", err, &stderr)
	}
	// Decode from a copy: a decoder drains the buffer it reads.
	raw := bytes.Clone(stdout.Bytes())
	var result adhoclease.BindingRecoveryResult
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		t.Fatalf("stdout did not contain exactly one object: %v", err)
	}
	if !result.GuardAbsent || result.BindingID != row.ID || result.Settlement != "never-reserved" || !bytes.Contains(raw, []byte(`"settlement":"never-reserved"`)) ||
		!strings.Contains(stderr.String(), "recover-binding operation_id="+result.Receipt.OperationID+"\n") {
		t.Fatalf("missing settlement receipt or stderr announcement: %s", &stderr)
	}
	replay := enrollmentChild(t, "enroll-cli", "adhoc", "recover-binding", row.ID, "--root", f.root,
		"--expected-record", row.Digest, "--reason", "retire interrupted binding", "--json")
	replayOutput, err := replay.Output()
	if err != nil || !bytes.Contains(replayOutput, []byte(`"settlement":"never-reserved"`)) ||
		!bytes.Contains(replayOutput, []byte(`"replayed":true`)) {
		t.Fatalf("never-reserved settlement missing from replay: %v %s", err, replayOutput)
	}
	t.Log("confirmation and replay reported never-reserved")
}
