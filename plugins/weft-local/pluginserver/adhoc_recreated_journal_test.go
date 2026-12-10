package pluginserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestAdhocReferenceRecreatedJournalRetainsOldRights(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	old := f.issue(t, f.request(t, "progress"))
	path := filepath.Join(f.root, ".weft", "daemon.db")
	layout, err := f.runtimeInputs(t).Layout()
	if err != nil {
		t.Fatal(err)
	}
	oldConfig, err := admissionstore.New(path).AdhocConfig(t.Context(), layout, f.runtimeInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.host.Close(); err != nil {
		t.Fatal(err)
	}
	retained := filepath.Join(t.TempDir(), "retained-journal.db")
	if err = os.Rename(path, retained); err != nil {
		t.Fatal(err)
	}
	journal := admissionstore.New(path)
	if err = journal.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	cfg, err := journal.AdhocConfig(t.Context(), layout, f.runtimeInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IssuerDirectory == oldConfig.IssuerDirectory {
		t.Fatal("replacement journal reused old issuer chain")
	}
	replacement, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := replacement.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = replacement.Fence(t.Context(), f.adapter.Grant); err == nil {
		t.Fatal("new journal retired outstanding old right")
	}
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("new journal cleared old provider guard")
	}
	// A delayed right from the retained issuer can still commit. No J2 fence or
	// new empty inventory may be used as a claim that its old effect is gone.
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := f.adapter.Call(t.Context(), daemonproto.MethodTaskAdhocApply, raw)
	if err != nil {
		t.Fatal(err)
	}
	result, err := daemonproto.DecodeAdhocEffectResult(reply, old)
	if err != nil || result.Receipt.Phase == "refused" {
		t.Fatalf("old delayed right=%+v %v", result, err)
	}
	if f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("delayed commit lost old guard")
	}
	// J2 is independently usable for provider-free work.
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "replacement", Kind: "enqueue", Key: "taskless", Digest: "input", Placement: "adhoc", FrozenRequest: []byte(`{}`)}, func() string { return "replacement-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	grant, err := replacement.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: f.root, TTL: time.Minute, Cadence: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err = replacement.Fence(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	if err = replacement.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(retained, path); err != nil {
		t.Fatal(err)
	}
	recovered, err := adhoclease.Open(t.Context(), oldConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := recovered.Close(); err != nil {
			t.Error(err)
		}
	})
	if err = recovered.ResolveTaskEffect(t.Context(), f.adapter.Grant, old, reply); err != nil {
		t.Fatal(err)
	}
	if err = recovered.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal("old exact receipt recovery failed:", err)
	}
}
