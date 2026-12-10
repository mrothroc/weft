//go:build darwin || linux

package processtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestAdhocBindingRecoveryListWithoutWorkspace(t *testing.T) {
	f := newEnrollmentFixture(t)
	cliFixtureGit(t, f.root, "init")
	cfg := f.seed(t)
	journal := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db"))
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{
		Scope: "fixture", Kind: "enqueue", Key: "key", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{}`),
	}, func() string { return "interrupted-run" })
	if err != nil {
		t.Fatal(err)
	}
	run, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	store, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	grant, err := store.Acquire(t.Context(), adhoclease.GrantRequest{
		Admission: run, SourceRoot: f.root, TaskRef: "task", TTL: time.Minute, Cadence: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := store.RequestTaskBinding(t.Context(), grant, "owner", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Fence(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	out, err := enrollmentChild(t, "enroll-cli", "workspace", "recovery-list", "--root", f.root).CombinedOutput()
	if err != nil {
		t.Fatalf("recovery-list failed: %v\n%s", err, out)
	}
	var list struct {
		Source   string            `json:"source"`
		Entries  []json.RawMessage `json:"entries"`
		Scan     string            `json:"binding_scan"`
		Bindings []struct {
			ID      string   `json:"binding_id"`
			Run     string   `json:"run_id"`
			State   string   `json:"grant_state"`
			Digest  string   `json:"record_digest"`
			Command []string `json:"command"`
			Reason  string   `json:"reason"`
		} `json:"retained_bindings"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Bindings) != 1 {
		t.Fatalf("retained binding missing from recovery-list: %s", out)
	}
	row := list.Bindings[0]
	if list.Scan != "complete" || list.Source != f.root || list.Entries == nil || len(list.Entries) != 0 ||
		row.ID != binding.ID || row.Run != run.RunID || row.State != "revoked" || len(row.Digest) != 64 ||
		row.Reason != "retained task binding: use weft adhoc recover-binding" ||
		!slices.Equal(row.Command, []string{"weft", "adhoc", "recover-binding", binding.ID, "--root", f.root, "--expected-record", row.Digest, "--reason", "<reason>"}) {
		t.Fatalf("unexpected discovery row: %s", out)
	}
	t.Log("recovery-list showed the exact retained binding without a worktree")

	child := enrollmentChild(t, "enroll-cli", "adhoc", "recover-binding", binding.ID, "--root", f.root,
		"--expected-record", row.Digest, "--reason", "live owner control")
	refusal := "binding recovery refused: owning run is live"
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		refusal = "binding recovery refused: owning run liveness is unproven"
	}
	if out, err := child.CombinedOutput(); err == nil || !strings.Contains(string(out), refusal) {
		t.Fatalf("owning dispatcher did not prevent settlement: %v\n%s", err, out)
	}
}
