package pluginserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// executionMutationAudit owns every backend created by one test, including
// superseded registrations and backends borrowed by copies of its fixture.
type executionMutationAudit struct {
	mu       sync.Mutex
	backends map[*daemonWorkerBackend]struct{}
}

func newExecutionMutationAudit() *executionMutationAudit {
	return &executionMutationAudit{backends: make(map[*daemonWorkerBackend]struct{})}
}

const executionMutationAuditMissing = "execution-mutation audit not registered for this fixture"

func (a *executionMutationAudit) requireRegistered(t executionMutationReporter) bool {
	t.Helper()
	if a == nil || a.backends == nil {
		t.Fatalf("%s", executionMutationAuditMissing)
		return false
	}
	return true
}

func (a *executionMutationAudit) track(t executionMutationReporter, b *daemonWorkerBackend) *daemonWorkerBackend {
	t.Helper()
	if !a.requireRegistered(t) {
		return nil
	}
	a.mu.Lock()
	a.backends[b] = struct{}{}
	a.mu.Unlock()
	return b
}

func (a *executionMutationAudit) snapshot(t executionMutationReporter) []string {
	t.Helper()
	if !a.requireRegistered(t) {
		return nil
	}
	a.mu.Lock()
	owned := make(map[*daemonWorkerBackend]struct{}, len(a.backends))
	for b := range a.backends {
		owned[b] = struct{}{}
	}
	a.mu.Unlock()
	return executionMutationLeakSnapshot(owned)
}

// A nil filter is reserved for the unconditional package-end census.
func executionMutationLeakSnapshot(owned map[*daemonWorkerBackend]struct{}) []string {
	type entry struct {
		key  executionMutationKey
		refs int
	}
	executionMutations.Lock()
	var entries []entry
	for key, gate := range executionMutations.entries {
		if owned != nil {
			if _, ok := owned[key.backend]; !ok {
				continue
			}
		}
		entries = append(entries, entry{key: key, refs: gate.refs})
	}
	executionMutations.Unlock()
	result := make([]string, 0, len(entries))
	for _, e := range entries {
		// The canonical fingerprint identifies the binding without disclosing
		// its bearer token. Snapshot mutable gate data before formatting.
		raw, err := json.Marshal(e.key.binding.Canonical())
		if err != nil {
			panic(err)
		}
		result = append(result, fmt.Sprintf("backend=%p binding=%x generation=%q refs=%d", e.key.backend, sha256.Sum256(raw), e.key.binding.Lease.Generation, e.refs))
	}
	sort.Strings(result)
	return result
}

type executionMutationReporter interface {
	Helper()
	Errorf(string, ...any)
	Fatalf(string, ...any)
}

func (a *executionMutationAudit) check(t executionMutationReporter) {
	t.Helper()
	assertExecutionMutationGatesEmpty(t, a)
}

// RunWithExecutionMutationAuditForTest lets the external TestMain compose the
// private map audit inside runtimeenv.Run without exporting production state.
func RunWithExecutionMutationAuditForTest(run func() int, diagnostics io.Writer) int {
	code := run()
	entries := executionMutationLeakSnapshot(nil)
	if len(entries) != 0 {
		if _, err := fmt.Fprintf(diagnostics, "TestMain mutation gate entries leaked: %d (m.Run=%d)\n", len(entries), code); err != nil && code == 0 {
			code = 1
		}
		for _, entry := range entries {
			if _, err := fmt.Fprintln(diagnostics, entry); err != nil && code == 0 {
				code = 1
			}
		}
		if code == 0 {
			code = 1
		}
	}
	return code
}

const executionMutationAuditRole = "WEFT_TEST_MUTATION_AUDIT_ROLE"

// The child fixture returns normally when unselected; it adds no skipped test.
func TestExecutionMutationAuditLeakFixture(t *testing.T) {
	role := os.Getenv(executionMutationAuditRole)
	if role == "" {
		return
	}
	t.Parallel()
	audit := newExecutionMutationAudit()
	backend := &daemonWorkerBackend{}
	if role != "orphan" {
		audit.track(t, backend)
	}
	if role == "secondary" {
		// A copied fixture retains the same owner set when its backend changes.
		copied := audit
		backend = copied.track(t, &daemonWorkerBackend{})
	}
	binding := executor.LeaseBinding{TaskID: "audit-subject", ExecutionID: "audit-execution", Lease: executor.LeaseRef{Token: "audit-private-bearer", Generation: "1"}}
	release, err := acquireExecutionMutation(context.Background(), backend, binding)
	if err != nil {
		t.Fatal(err)
	}
	switch role {
	case "owned", "secondary":
		// Deliberately retain the entry so both checkpoints see the same leak.
		t.Cleanup(func() { audit.check(t) })
	case "orphan":
		// No local assertion: m.Run succeeds and TestMain must still fail.
	case "orphan_probe":
		// The expected-failure reporter proves the same scoped predicate rejects
		// the entry, without marking m.Run failed before the package census.
		probe := &executionMutationFailureProbe{}
		audit.check(probe)
		if probe.failures != 1 {
			t.Fatalf("scoped leak probe failures=%d, want 1", probe.failures)
		}
		if _, err := fmt.Println("SCOPED_PROBE: " + probe.message); err != nil {
			t.Fatalf("write scoped leak probe: %v", err)
		}
	case "clean", "already_failed":
		release()
		audit.check(t)
		if role == "already_failed" {
			t.Error("audit existing failure control")
		}
	default:
		release()
		t.Fatalf("unknown mutation audit fixture role %q", role)
	}
}

type executionMutationFailureProbe struct {
	failures int
	message  string
}

func (*executionMutationFailureProbe) Helper() {}
func (p *executionMutationFailureProbe) Fatalf(format string, args ...any) {
	p.Errorf(format, args...)
}
func (p *executionMutationFailureProbe) Errorf(format string, args ...any) {
	p.failures++
	p.message = fmt.Sprintf(format, args...)
}

func TestExecutionMutationAuditControls(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"owned", "secondary", "orphan", "orphan_probe", "clean", "already_failed"} {
		t.Run(role, func(t *testing.T) {
			cmd := exec.Command(binary, "-test.run=^TestExecutionMutationAuditLeakFixture$", "-test.count=1", "-test.v")
			for _, value := range os.Environ() {
				if !strings.HasPrefix(value, executionMutationAuditRole+"=") {
					cmd.Env = append(cmd.Env, value)
				}
			}
			cmd.Env = append(cmd.Env, executionMutationAuditRole+"="+role)
			output, runErr := cmd.CombinedOutput()
			text := string(output)
			if role == "clean" {
				if runErr != nil || strings.Contains(text, "entries leaked") {
					t.Fatalf("clean audit child: %v\n%s", runErr, text)
				}
				return
			}
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("negative audit child: %v\n%s", runErr, text)
			}
			if role == "already_failed" {
				if !strings.Contains(text, "audit existing failure control") || strings.Contains(text, "entries leaked") {
					t.Fatalf("existing failure masked: %s", text)
				}
				return
			}
			code := "1"
			if role == "orphan" || role == "orphan_probe" {
				code = "0"
			}
			if !strings.Contains(text, "TestMain mutation gate entries leaked: 1 (m.Run="+code+")") || !strings.Contains(text, "backend=") || !strings.Contains(text, "binding=") {
				t.Fatalf("package audit missed leak: %s", text)
			}
			if strings.Contains(text, "audit-private-bearer") {
				t.Fatalf("audit exposed a bearer token: %s", text)
			}
			if role == "owned" || role == "secondary" {
				if !strings.Contains(text, "mutation gate entries leaked: 1\n") || !strings.Contains(text, "--- FAIL: TestExecutionMutationAuditLeakFixture") {
					t.Fatalf("own scoped assertion missed leak: %s", text)
				}
			}
			if role == "orphan_probe" && !strings.Contains(text, "SCOPED_PROBE: mutation gate entries leaked: 1") {
				t.Fatalf("scoped predicate did not reject the last-test leak: %s", text)
			}
			t.Logf("%s: local/whole-map evidence\n%s", role, text)
		})
	}
}

func TestExecutionMutationAuditScopeIsolation(t *testing.T) {
	t.Parallel()
	a, b := newExecutionMutationAudit(), newExecutionMutationAudit()
	first, second := a.track(t, &daemonWorkerBackend{}), b.track(t, &daemonWorkerBackend{})
	binding := executor.LeaseBinding{ExecutionID: "audit-foreign", Lease: executor.LeaseRef{Token: "audit-private-bearer", Generation: "1"}}
	releaseB, err := acquireExecutionMutation(t.Context(), second, binding)
	if err != nil {
		t.Fatal(err)
	}
	dropB := sync.OnceFunc(releaseB)
	t.Cleanup(dropB)
	releaseA, err := acquireExecutionMutation(t.Context(), first, binding)
	if err != nil {
		t.Fatal(err)
	}
	releaseA()
	a.check(t)
	if got := b.snapshot(t); len(got) != 1 {
		t.Fatalf("foreign live entry lost: %v", got)
	}
	dropB()
	b.check(t)
}

func TestExecutionMutationAuditRunStatus(t *testing.T) {
	for _, code := range []int{0, 7} {
		var diagnostics bytes.Buffer
		calls := 0
		got := RunWithExecutionMutationAuditForTest(func() int { calls++; return code }, &diagnostics)
		if got != code || calls != 1 || diagnostics.Len() != 0 {
			t.Fatalf("audit status=%d calls=%d diagnostics=%q", got, calls, diagnostics.String())
		}
	}
}

func TestExecutionMutationAuditBindingsAndRefs(t *testing.T) {
	audit := newExecutionMutationAudit()
	backend := audit.track(t, &daemonWorkerBackend{})
	t.Cleanup(func() { audit.check(t) })
	binding := executor.LeaseBinding{ExecutionID: "audit-bindings", Lease: executor.LeaseRef{Token: "audit-private-bearer", Generation: "1"}}
	first, err := acquireExecutionMutation(t.Context(), backend, binding)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := acquireExecutionMutation(ctx, backend, binding); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled audit waiter: %v", err)
	}
	copied := audit
	copied.track(t, &daemonWorkerBackend{})
	binding.Lease.Generation = "2"
	second, err := acquireExecutionMutation(t.Context(), backend, binding)
	if err != nil {
		t.Fatal(err)
	}
	defer second()
	entries := audit.snapshot(t)
	if len(entries) != 2 || !sort.StringsAreSorted(entries) {
		t.Fatalf("owned binding entries: %v", entries)
	}
	for _, entry := range entries {
		if !strings.Contains(entry, "refs=1") || strings.Contains(entry, "audit-private-bearer") {
			t.Fatalf("unsafe or incorrect refcount snapshot: %s", entry)
		}
	}
	probe := &executionMutationFailureProbe{}
	audit.check(probe)
	if probe.failures != 1 || probe.message != "mutation gate entries leaked: 2" {
		t.Fatalf("scoped binding count: failures=%d message=%q", probe.failures, probe.message)
	}
}

func TestExecutionMutationAuditLeakedRunStatus(t *testing.T) {
	audit := newExecutionMutationAudit()
	backend := audit.track(t, &daemonWorkerBackend{})
	t.Cleanup(func() { audit.check(t) })
	binding := executor.LeaseBinding{ExecutionID: "audit-run-status", Lease: executor.LeaseRef{Token: "audit-private-bearer", Generation: "1"}}
	release, err := acquireExecutionMutation(t.Context(), backend, binding)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, code := range []int{0, 7} {
		calls := 0
		var diagnostics bytes.Buffer
		got := RunWithExecutionMutationAuditForTest(func() int { calls++; return code }, &diagnostics)
		want := code
		if want == 0 {
			want = 1
		}
		text := diagnostics.String()
		if got != want || calls != 1 || !strings.Contains(text, fmt.Sprintf("TestMain mutation gate entries leaked: 1 (m.Run=%d)", code)) {
			t.Fatalf("leaked run status=%d calls=%d diagnostics=%q", got, calls, text)
		}
		if !strings.Contains(text, "refs=1") || strings.Contains(text, "audit-private-bearer") {
			t.Fatalf("unsafe or missing leaked run evidence: %s", text)
		}
	}
	binding.Lease.Generation = "2"
	second, err := acquireExecutionMutation(t.Context(), backend, binding)
	if err != nil {
		t.Fatal(err)
	}
	defer second()
	for _, code := range []int{0, 7} {
		for _, failAt := range []int{0, 1, 2, 3} {
			diagnostics := &executionMutationAuditFailingWriter{failAt: failAt}
			got := RunWithExecutionMutationAuditForTest(func() int { return code }, diagnostics)
			want := code
			if want == 0 {
				want = 1
			}
			if got != want || diagnostics.calls != 3 {
				t.Fatalf("diagnostic failure at write %d: status=%d want=%d attempts=%d want=3", failAt, got, want, diagnostics.calls)
			}
		}
	}
}

type executionMutationAuditFailingWriter struct {
	failAt int
	calls  int
}

func (w *executionMutationAuditFailingWriter) Write(data []byte) (int, error) {
	w.calls++
	if w.failAt == 0 || w.calls == w.failAt {
		return 0, errors.New("audit diagnostic write control")
	}
	return len(data), nil
}

// Missing registration must fail this child test before store or native-host
// setup, leaving TestMain able to finish the rest of the package normally.
func TestExecutionMutationAuditRegistrationFixture(t *testing.T) {
	role := os.Getenv(executionMutationAuditRole)
	if role == "" {
		return
	}
	var missing *executionMutationAudit
	switch role {
	case "missing_fixture":
		fixture := &terminalLockFixture{t: t} // Deliberately omit registration.
		fixture.backend("unregistered")
	case "missing_constructor":
		newTerminalLockFixture(t, nil)
	case "missing_track":
		missing.track(t, &daemonWorkerBackend{})
	case "missing_check":
		missing.check(t)
	case "uninitialized_track":
		(&executionMutationAudit{}).track(t, &daemonWorkerBackend{})
	case "uninitialized_check":
		(&executionMutationAudit{}).check(t)
	default:
		t.Fatalf("unknown registration fixture role %q", role)
	}
	t.Fatal("missing audit registration was accepted")
}

func TestExecutionMutationAuditRegistrationControls(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"missing_fixture", "missing_constructor", "missing_track", "missing_check", "uninitialized_track", "uninitialized_check"} {
		t.Run(role, func(t *testing.T) {
			cmd := exec.Command(binary, "-test.run=^TestExecutionMutationAuditRegistrationFixture$", "-test.count=1", "-test.v")
			for _, value := range os.Environ() {
				if !strings.HasPrefix(value, executionMutationAuditRole+"=") {
					cmd.Env = append(cmd.Env, value)
				}
			}
			cmd.Env = append(cmd.Env, executionMutationAuditRole+"="+role)
			output, runErr := cmd.CombinedOutput()
			text := string(output)
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("unregistered audit child: %v\n%s", runErr, text)
			}
			if !strings.Contains(text, "--- FAIL: TestExecutionMutationAuditRegistrationFixture") || !strings.Contains(text, executionMutationAuditMissing) || strings.Contains(text, "panic:") || strings.Contains(text, "missing audit registration was accepted") {
				t.Fatalf("registration did not fail attributably: %s", text)
			}
			t.Logf("%s: %s", role, text)
		})
	}
}

func TestExecutionMutationAuditFixtureCopyOwnership(t *testing.T) {
	audit := newExecutionMutationAudit()
	t.Cleanup(func() { audit.check(t) })
	fixture := &terminalLockFixture{t: t, audit: audit}
	fixture.b = fixture.audit.track(t, &daemonWorkerBackend{})
	copied := *fixture
	copied.b = copied.audit.track(t, &daemonWorkerBackend{})
	if copied.audit != fixture.audit || copied.b == fixture.b {
		t.Fatal("fixture copy lost its shared audit or independent backend")
	}
	binding := executor.LeaseBinding{ExecutionID: "audit-fixture-copy", Lease: executor.LeaseRef{Token: "audit-private-bearer", Generation: "1"}}
	first, err := acquireExecutionMutation(t.Context(), fixture.b, binding)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	second, err := acquireExecutionMutation(t.Context(), copied.b, binding)
	if err != nil {
		t.Fatal(err)
	}
	defer second()
	if got := fixture.audit.snapshot(t); len(got) != 2 {
		t.Fatalf("fixture owner union lost an original or copied backend: %v", got)
	}
}
