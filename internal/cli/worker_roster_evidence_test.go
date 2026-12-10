package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
)

type rosterVerdict struct {
	Location string `json:"location"`
	State    string `json:"status"`
	Evidence string `json:"evidence_level"`
}

func rosterEvidenceRegistry(t *testing.T) *runtimeregistry.Registry {
	t.Helper()
	runtimeRoot := t.TempDir()
	if err := os.Chmod(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtimeRoot)
	reg, err := runtimeregistry.NewWithInputs(runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	oldFleet, oldDrain := workerFleetAdvertised, processDrainListingAdvertised
	t.Cleanup(func() {
		workerFleetAdvertised, processDrainListingAdvertised = oldFleet, oldDrain
	})
	workerFleetAdvertised = func() bool { return true }
	processDrainListingAdvertised = func() bool { return false }
	return reg
}

func executeWorkerList(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := newWorkerListCommand(runtimepath.Capture())
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(append([]string{}, args...))
	err := cmd.ExecuteContext(t.Context())
	return out.String(), stderr.String(), err
}

func assertRosterTable(t *testing.T, out string, want map[string]rosterVerdict) {
	t.Helper()
	got := map[string]rosterVerdict{}
	heading := false
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "WORKER" {
			heading = strings.Join(fields, " ") == "WORKER LOCATION MODE STATE SHAPE EVIDENCE LAST LEASE LOSS"
			continue
		}
		if !heading || fields[0] == "process-drain" || strings.HasPrefix(line, "  ") {
			continue
		}
		if len(fields) < 7 {
			t.Fatalf("incomplete worker row: %q", line)
		}
		if _, duplicate := got[fields[0]]; duplicate {
			t.Fatalf("duplicate worker row: %q", line)
		}
		got[fields[0]] = rosterVerdict{fields[1], fields[3], fields[5]}
	}
	if !heading || !maps.Equal(got, want) {
		t.Fatalf("table verdicts = %+v, want %+v:\n%s", got, want, out)
	}
}

type rosterEvidenceOutput struct {
	ObservedAt *time.Time `json:"observed_at"`
	Workers    []struct {
		WorkerID string `json:"worker_id"`
		rosterVerdict
		Mode   string                            `json:"process_drain_mode"`
		Drains []public.WorkerProcessDrainStatus `json:"process_drains"`
	} `json:"workers"`
}

func assertRosterJSON(t *testing.T, out string, want map[string]rosterVerdict) rosterEvidenceOutput {
	t.Helper()
	var result rosterEvidenceOutput
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Workers == nil || strings.Contains(out, `"_meta"`) {
		t.Fatalf("invalid worker JSON: %v %s", err, out)
	}
	got := map[string]rosterVerdict{}
	for _, item := range result.Workers {
		if _, duplicate := got[item.WorkerID]; duplicate {
			t.Fatalf("duplicate worker in JSON: %s", out)
		}
		got[item.WorkerID] = item.rosterVerdict
	}
	if !maps.Equal(got, want) {
		t.Fatalf("JSON verdicts = %+v, want %+v:\n%s", got, want, out)
	}
	return result
}

func runRosterEvidence(t *testing.T, args ...string) string {
	t.Helper()
	out, stderr, err := executeWorkerList(t, args...)
	if err != nil || stderr != "" {
		t.Fatalf("worker list %v: %v, stderr=%q, stdout=%q", args, err, stderr, out)
	}
	return out
}

func rosterListResponse(t *testing.T, result host.WorkerListResult) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func rosterFleetItem(id, hostname, status string) host.WorkerListItem {
	return host.WorkerListItem{WorkerID: id, Status: status, Labels: map[string]string{
		workerlabels.LabelClass: workerlabels.ClassSelfHosted,
		workerlabels.LabelHost:  hostname,
		workerlabels.LabelMode:  workerlabels.ModeHeadless,
		workerlabels.LabelShape: workerlabels.ShapePersistentProject,
	}}
}

func TestWorkerListRosterEvidence(t *testing.T) {
	reg := rosterEvidenceRegistry(t)
	pid := startSleeper(t)
	id := probeOrSkip(t, pid)
	if err := reg.Write(runtimeregistry.Entry{
		WorkerID: "worker-local", PID: pid, StartedAt: id.StartedAt, Exe: id.Exe,
		ProjectRoot: t.TempDir(), Mode: runtimeregistry.ModeForeground,
	}); err != nil {
		t.Fatal(err)
	}
	fleet := rosterFleetItem("worker-remote", workerlabels.Hostname()+"-other", "reachable")
	responses := map[string]json.RawMessage{}
	tr := withFakeDaemonRouter(t, responses)
	list := func() {
		responses[host.MethodWorkerList] = rosterListResponse(t, host.WorkerListResult{Workers: []host.WorkerListItem{fleet}})
	}
	list()
	want := map[string]rosterVerdict{
		"worker-local":  {"local", "alive", "verified_local"},
		"worker-remote": {"remote", "reachable", "remote_reported"},
	}
	table := runRosterEvidence(t)
	assertRosterTable(t, table, want)
	raw := runRosterEvidence(t, "--output-format", "json")
	assertRosterJSON(t, raw, want)
	t.Logf("Two-worker table:\n%sTwo-worker JSON:\n%s", table, raw)
	for _, args := range [][]string{{"--json"}, {"--output-format=json", "--json=true"}} {
		if got := runRosterEvidence(t, args...); got != raw {
			t.Fatalf("JSON selector %v changed the output: %s", args, got)
		}
	}
	for _, args := range [][]string{{"--output-format=table"}, {"--output-format=table", "--json=false"}} {
		if got := runRosterEvidence(t, args...); got != table {
			t.Fatalf("table selector %v changed the output: %s", args, got)
		}
	}
	calls := len(tr.captured)
	for _, invalid := range []struct {
		args    []string
		message string
	}{
		{[]string{"--output-format=yaml"}, "must be json or table"},
		{[]string{"--output-format=table", "--json"}, "conflicts with --json"},
		{[]string{"--json=false", "--output-format=json"}, "conflicts with --json"},
	} {
		out, _, err := executeWorkerList(t, invalid.args...)
		if err == nil || !strings.Contains(err.Error(), invalid.message) || out != "" || len(tr.captured) != calls {
			t.Fatalf("invalid selector listed workers: %v, %q, %v", invalid.args, out, err)
		}
	}
	fleet.Labels[workerlabels.LabelHost] = workerlabels.Hostname()
	now := time.Now().UTC()
	fleet.LastSeen = &now
	fleet.Status = "healthy"
	list()
	want["worker-remote"] = rosterVerdict{"local", "unknown", "remote_reported"}
	assertRosterTable(t, runRosterEvidence(t), want)
	assertRosterJSON(t, runRosterEvidence(t, "--output-format=json"), want)

	responses[host.MethodWorkerList] = json.RawMessage(`{"workers":[{"worker_id":""}]}`)
	delete(want, "worker-remote")
	out, stderr, err := executeWorkerList(t, "--json")
	if err != nil || !strings.Contains(stderr, "warning: worker fleet unavailable:") {
		t.Fatalf("fleet failure did not warn and retain roster: %v, %q", err, stderr)
	}
	assertRosterJSON(t, out, want)
}

func TestWorkerListRosterReadinessRefusals(t *testing.T) {
	t.Run("credential_401", func(t *testing.T) {
		reg := rosterEvidenceRegistry(t)
		now := time.Now().UTC()
		fixture := &rosterCredentialFixture{now: now}
		pm := plugin.NewPluginManager()
		t.Cleanup(func() { _ = pm.Close() })
		pm.InsertTestPlugin("fixture", &plugin.ManagedPlugin{
			Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture"}, Source: plugin.SourceUser},
			Transport:  fixture, State: plugin.StateActive, ActiveComps: map[string]bool{host.ComponentDaemon: true},
		})
		credential := workercred.Credential{WorkerID: "rejected-worker"}
		_, _, backend := newPluginWorkerCredentialBackend(plugin.NewComponentRouter(pm), &memoryWorkerCredentialSource{credential: credential}, credential)
		if _, err := backend.Heartbeat(t.Context()); err != nil || !fixture.lastContact.Equal(now) {
			t.Fatalf("initial accepted heartbeat failed: %v, last contact %s", err, fixture.lastContact)
		}
		fixture.now = now.Add(time.Second)
		fixture.reject = true
		statusReader, statusWriter, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = statusReader.Close(); _ = statusWriter.Close() })
		deadline := time.Now().Add(5 * time.Second)
		bounded, stop := context.WithDeadline(t.Context(), deadline)
		defer stop()
		ctx, cancel := context.WithCancelCause(bounded)
		defer cancel(nil)
		startup := &headlessStartup{
			ctx: ctx, cancel: cancel, status: statusWriter, attempt: "fixture",
			deadline: deadline, decision: make(chan error),
		}
		published := false
		ready := newReadyAfterRegister(newPreRegisteredLifecycle(backend, credential.WorkerID), func() error {
			published = true
			return errors.Join(writeSelfEntry(reg, credential.WorkerID, runtimeregistry.ModeHeadless, ""), startup.ready())
		})
		ready.startup = startup
		reply, err := ready.Register(ctx, coreworker.WorkerIdentity{WorkerID: credential.WorkerID})
		var refused *plugin.ProtocolError
		if !errors.As(err, &refused) || refused.Code != host.CodeUnauthorized || reply.Accepted || published {
			t.Fatalf("401 published readiness or lost the refusal: %+v %v, published=%t", reply, err, published)
		}
		if want := []string{host.MethodWorkerHeartbeat, host.MethodWorkerHeartbeat, host.MethodWorkerRefresh}; !slices.Equal(fixture.calls, want) || !fixture.lastContact.Equal(now) {
			t.Fatalf("credential call order or qualifying sample changed: calls=%v last=%s", fixture.calls, fixture.lastContact)
		}
		_ = statusWriter.Close()
		if frame, err := io.ReadAll(statusReader); err != nil || len(frame) != 0 || startup.committed.Load() {
			t.Fatalf("refused startup produced a readiness frame or commit: %q, %v", frame, err)
		}
		assertRosterRegistryEmpty(t, reg)
		responses := map[string]json.RawMessage{}
		withFakeDaemonRouter(t, responses)
		for _, sample := range []struct {
			age    time.Duration
			status string
		}{{time.Second, "reachable"}, {time.Minute, "stale"}} {
			fixture.now = now.Add(sample.age)
			responses[host.MethodWorkerList] = rosterListResponse(t, fixture.list())
			want := map[string]rosterVerdict{
				credential.WorkerID: {"local", sample.status, "remote_reported"},
				"registered-only":   {"local", "unknown", "remote_reported"},
			}
			assertRosterTable(t, runRosterEvidence(t), want)
			assertRosterJSON(t, runRosterEvidence(t, "--output-format=json"), want)
		}
	})
}

func assertRosterRegistryEmpty(t *testing.T, reg *runtimeregistry.Registry) {
	t.Helper()
	if entries, err := reg.List(); err != nil || len(entries) != 0 {
		t.Fatalf("refused worker published a local entry: %+v, %v", entries, err)
	}
}

type rosterCredentialFixture struct {
	fakeDaemonTransport
	now, lastContact time.Time
	reject           bool
	calls            []string
}

func (f *rosterCredentialFixture) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	f.calls = append(f.calls, req.Method)
	reply := &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID}
	switch req.Method {
	case host.MethodWorkerHeartbeat:
		if !f.reject {
			f.lastContact = f.now
			reply.Result = json.RawMessage(`{"ok":true}`)
			return reply, nil
		}
	case host.MethodWorkerRefresh:
	default:
		return nil, fmt.Errorf("unexpected credential fixture method %s", req.Method)
	}
	reply.Error = &plugin.ProtocolError{Code: host.CodeUnauthorized, Message: "fixture refused with HTTP 401"}
	return reply, nil
}

func (f *rosterCredentialFixture) list() host.WorkerListResult {
	status := "reachable"
	if f.now.Sub(f.lastContact) > 30*time.Second {
		status = "stale"
	}
	worker := rosterFleetItem("rejected-worker", workerlabels.Hostname(), status)
	worker.LastSeen = &f.lastContact
	return host.WorkerListResult{Workers: []host.WorkerListItem{
		worker, rosterFleetItem("registered-only", workerlabels.Hostname(), "unknown"),
	}}
}
