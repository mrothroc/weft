//go:build darwin || linux

package workerhardening

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type hardeningBinaries struct{ host, provider, adapter, core, recovery, start, source, manifest string }

// Set only in a disposable test-source control; checked-out production is never
// edited. Empty selects the unmodified source snapshot.
const hardeningMutation = ""

func hardeningMutate(t *testing.T, source string) {
	t.Helper()
	patch := func(path, old, replacement string) {
		path = filepath.Join(source, path)
		data, err := hardeningReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(data), old) != 1 {
			t.Fatalf("mutation source shape changed: %s", filepath.Base(path))
		}
		changed := strings.Replace(string(data), old, replacement, 1)
		if err := hardeningWriteFile(filepath.Clean(path), []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
		t.Logf("mutation=%s file=%s before=%x after=%x", hardeningMutation, filepath.Base(path), sha256.Sum256(data), sha256.Sum256([]byte(changed)))
	}
	switch hardeningMutation {
	case "":
		return
	case "start-drop-trusted-cause":
		patch("core/execproc/process_evidence_collector.go", `if !errors.As(err, &observation) && (!errors.As(err, &start) || start.Proof() == nil) {`, `if !errors.As(err, &observation) {`)
		patch("internal/executor/cliexec/cliexec.go", `Err:          result.Err,`, `Err:          nil,`)
	case "start-engine-transient-retry":
		patch("core/executor/attempt_drain.go", `return s.startResult`, `return err`)
	case "outcome-drop-drain":
		patch("core/worker/worker_hardening_client_test.go", `call.ProcessDrain = &drain`, `call.ProcessDrain = nil; _ = drain // Mutation: omit the context drain at the proxy boundary.`)
	case "outcome-confirmed-guard":
		patch("core/executor/run_finalizer_outcome.go", `l.retired || l.loss != nil || l.confirmed || (legacyAccepted`, `l.retired || l.loss != nil || (legacyAccepted`)
	case "result-workflow-reconcile":
		patch("core/worker/workflow.go", `if err := executor.ReconcileWorkspaceResult(ctx, w.provisioner, workspace, executor.ProvisionOptsFromLease(*lease).Lease); err != nil {
				return err
			}`, `// Mutation: omit the workflow reconciliation entry.`)
	case "result-flat-reconcile":
		patch("core/executor/runtime.go", `if err := ReconcileWorkspaceResult(ctx, r.provisioner, workspace, ProvisionOptsFromLease(r.lease).Lease); err != nil {
				return err
			}`, `// Mutation: omit the flat reconciliation entry.`)
	case "engine-filter":
		patch("plugins/weft-local/internal/storage/sqlite/queue_engines.go", `return "(" + queueEngineExpression`, `if len(args)>0{return "(1=1)",nil};return "(" + queueEngineExpression`)
		patch("plugins/weft-local/internal/storage/sqlite/queue_engines.go", `return slices.Contains(l.engines, spec.RequiredEngine)`, `return slices.Contains(l.engines, spec.RequiredEngine) || true`)
	case "internal":
		patch("plugins/weft-local/pluginserver/bridge_daemon_lease_preparation.go", `wire := daemonproto.LeaseAcquisitionFailure(phase, category, unknown)`, `wire := daemonproto.LeaseAcquisitionFailure(phase, category, unknown); wire.Code="INTERNAL"`)
	case "post-grant":
		patch("plugins/weft-local/internal/storage/sqlite/queue_prepared.go", `var rec *QueueLeaseRecord`, `var rec *QueueLeaseRecord; var preparationErr error`)
		patch("plugins/weft-local/internal/storage/sqlite/queue_prepared.go", `if err = prepare(ctx, scoped, rec); err != nil {
				return err
			}`, `if err = prepare(ctx, scoped, rec); err != nil {
    preparationErr=err;return nil
   }`)
		patch("plugins/weft-local/internal/storage/sqlite/queue_prepared.go", `l.trackGrant(rec.Run.Lease)
	return rec, nil`, `if preparationErr!=nil{return nil,preparationErr};l.trackGrant(rec.Run.Lease)
	return rec, nil`)
	case "cadence":
		patch("core/worker/lease_renewal_retry.go", `requestDeadline := deadline`, `requestDeadline := deadline; if !initial && start.Add(c.cadence).Before(requestDeadline){requestDeadline=start.Add(c.cadence)}`)
	case "transient-loss":
		patch("core/worker/lease_renewal.go", `if !initial && executor.IsRenewalTransient(reply.err, c.handle.binding) {`, `if false && !initial && executor.IsRenewalTransient(reply.err, c.handle.binding) {`)
	case "contention-overrun":
		patch("core/worker/worker_hardening_renewal_companion_test.go", `publications := make([]hardeningReply, 8) // real-clock publication budget`, `publications := make([]hardeningReply, 8) // real-clock publication budget
        <-windowCtx.Done()`)
	case "capacity-hide-held":
		patch("plugins/weft-local/pluginserver/bridge_daemon_worker.go", `if h.CapacityState != "held" {`, `if h.CapacityState != "held" || h.WorkerID != "" {`)
	case "capacity-unknown-drained":
		patch("plugins/weft-local/pluginserver/bridge_daemon_process_drain.go", `if !loss && d != nil && d.State == "proven_drained" {`, `if !loss && d != nil && (d.State == "proven_drained" || d.State == "unknown") {`)
	case "recovery-release-revision":
		patch("plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go", `h.Provider != "weft-local" || h.Revision != p.ExpectedHoldRevision || h.CapacityState != "held"`, `h.Provider != "weft-local" || h.CapacityState != "held"`)
		patch("plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go", `release_receipt_json=? WHERE hold_id=? AND hold_revision=? AND capacity_state='held'`, `release_receipt_json=? WHERE hold_id=? AND capacity_state='held'`)
		patch("plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go", `string(receipt), h.ID, p.ExpectedHoldRevision)`, `string(receipt), h.ID)`)
	case "recovery-census-revision":
		patch("plugins/weft-local/internal/storage/sqlite/queue_process_recovery.go", `h.CapacityState != "held" || h.Revision != p.ExpectedHoldRevision`, `h.CapacityState != "held"`)
		patch("plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go", `retirement_proof_json=? WHERE hold_id=? AND hold_revision=? AND capacity_state='held'`, `retirement_proof_json=? WHERE hold_id=? AND capacity_state='held'`)
		patch("plugins/weft-local/internal/storage/sqlite/queue_process_hold_release.go", `string(proof), id, revision)`, `string(proof), id)`)
	case "heartbeat":
		patch("core/worker/loop.go", `w.renewLiveLeases()`, `// rolling renewal omitted by control`)
	case "token":
		patch("plugins/weft-local/internal/storage/sqlite/queue_authority.go", `return "id=? AND status='leased' AND lease_generation=?", []any{ref.Token, generation}`, `return "status='leased' AND lease_generation=?", []any{generation}`)
	case "generation":
		patch("plugins/weft-local/internal/storage/sqlite/queue_authority.go", `return "id=? AND status='leased' AND lease_generation=?", []any{ref.Token, generation}`, `return "id=? AND status='leased'", []any{ref.Token}`)
	case "provider-exit":
		patch("plugins/weft-local/pluginserver/worker_hardening_provider_fixture_test.go", `os.Exit(0)`, `os.Exit(23)`)
	case "lease-decoder":
		patch("internal/cli/daemon_worker_plugin_backend.go", `lease, err := daemonproto.DecodeWorkerLeaseForRequest(rawResult, params)`, `var lease daemonproto.WorkerLeaseResult; err := json.Unmarshal(rawResult,&lease)`)
	case "renewal-decoder":
		patch("internal/cli/daemon_worker_renewal.go", `err = daemonproto.DecodeRenewalError(ctx, err)`, `// decoder omitted by control`)
	case "proxy-port":
		patch("core/worker/worker_hardening_client_test.go", `func (c *hardeningClient) ProcessDrainPolicy()`, `func (c *hardeningClient) processDrainPolicy()`)
	case "proxy-sentinel":
		patch("core/worker/worker_hardening_client_test.go", `return sentinel`, `return errors.New(sentinel.Error())`)
	default:
		t.Fatal("unbound mutation control")
	}
}

// Keep compilation keys independent of the private snapshot directory.
func hardeningGo(t *testing.T, dir, pkg, output string) []byte {
	t.Helper()
	args := []string{"test", "-c", "-race", "-trimpath", "-p", "1", "-buildvcs=false", "-o", output, pkg}
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child compiler %v: %v\n%s", args, err, out)
	}
	return out
}

type hardeningProviderEdit struct {
	old, replacement string
	count            int
}

func rewriteHardeningProviderDecl(source fs.FS, file, name string, edits ...hardeningProviderEdit) (string, error) {
	data, err := fs.ReadFile(source, file)
	if err != nil {
		return "", fmt.Errorf("read provider fixture source for %s: %w", name, err)
	}
	set := token.NewFileSet()
	parsed, err := parser.ParseFile(set, file, data, 0)
	if err != nil {
		return "", fmt.Errorf("parse provider fixture source for %s: %w", name, err)
	}
	var declaration string
	matches := 0
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			declaration = string(data[set.Position(fn.Pos()).Offset:set.Position(fn.End()).Offset])
			matches++
		}
	}
	if matches != 1 {
		return "", fmt.Errorf("provider fixture source drift in %s: expected one %s declaration, found %d", file, name, matches)
	}
	for _, edit := range edits {
		if got := strings.Count(declaration, edit.old); got != edit.count {
			return "", fmt.Errorf("provider fixture source drift in %s (%s): expected %d occurrence(s) of %q, found %d", file, name, edit.count, edit.old, got)
		}
		declaration = strings.ReplaceAll(declaration, edit.old, edit.replacement)
	}
	return declaration, nil
}

const hardeningProviderDir = "plugins/weft-local/pluginserver"

func hardeningProviderSource(source fs.FS) ([]byte, error) {
	const worker = hardeningProviderDir + "/bridge_daemon_worker.go"
	const binding = hardeningProviderDir + "/bridge_daemon_worker_binding.go"
	const liveness = hardeningProviderDir + "/bridge_daemon_liveness.go"
	const renewal = hardeningProviderDir + "/bridge_daemon_renewal.go"
	const terminal = hardeningProviderDir + "/bridge_daemon_worker_terminal.go"
	generated := `package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)
`
	for _, spec := range []struct {
		file, name string
		edits      []hardeningProviderEdit
	}{
		{worker, "RegisterDaemonWorkerHandlers", []hardeningProviderEdit{
			{
				"func RegisterDaemonWorkerHandlers(r *Registry, p *weftlocal.Plugin, options ...func(DaemonWorkerRegistration)) []string {",
				"func registerHardeningWorker(r *Registry, p *weftlocal.Plugin, options ...func(DaemonWorkerRegistration)) []string {\n\tpulses := newHardeningPulseCoalescer(time.Now)", 1,
			},
			{"return newDaemonWorkerBackend(p)\n", "return hardeningProviderBackend(p)\n", 1},
			{"return b.handleRegister\n", "return hardeningProviderRegister(b, pulses)\n", 1},
			{"return b.handleRenew\n", "return hardeningProviderRenew(b)\n", 1},
			{"return b.handleComplete\n", "return hardeningProviderComplete(b)\n", 1},
			{"return b.handleHeartbeat\n", "return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {\n\treturn b.hardeningHandleHeartbeat(ctx, params, pulses)\n}\n", 1},
		}},
		{binding, "handleRegister", []hardeningProviderEdit{
			{
				"func (b *daemonWorkerBackend) handleRegister(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {",
				"func (b *daemonWorkerBackend) hardeningHandleRegister(ctx context.Context, params json.RawMessage, pulses *hardeningPulseCoalescer) (json.RawMessage, error) {", 1,
			},
			{"b.registrationAdvisory(admitted, ", "b.hardeningRegistrationAdvisory(admitted, pulses, ", 2},
		}},
		{binding, "registrationAdvisory", []hardeningProviderEdit{
			{
				"func (b *daemonWorkerBackend) registrationAdvisory(ctx context.Context, fixed *workerBinding) {",
				"func (b *daemonWorkerBackend) hardeningRegistrationAdvisory(ctx context.Context, pulses *hardeningPulseCoalescer, fixed *workerBinding) {", 1,
			},
			{"b.pulseIfRegistered(ctx)\n", "b.hardeningPulseIfRegistered(ctx, pulses)\n", 1},
		}},
		{worker, "handleHeartbeat", []hardeningProviderEdit{
			{
				"func (b *daemonWorkerBackend) handleHeartbeat(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {",
				"func (b *daemonWorkerBackend) hardeningHandleHeartbeat(ctx context.Context, _ json.RawMessage, pulses *hardeningPulseCoalescer) (json.RawMessage, error) {", 1,
			},
			{"b.pulseIfRegistered(ctx)\n", "b.hardeningPulseIfRegistered(ctx, pulses)\n", 1},
		}},
		{liveness, "pulseIfRegistered", []hardeningProviderEdit{
			{
				"func (b *daemonWorkerBackend) pulseIfRegistered(ctx context.Context) {",
				"func (b *daemonWorkerBackend) hardeningPulseIfRegistered(ctx context.Context, pulses *hardeningPulseCoalescer) {", 1,
			},
			{"b.recordPulse(ctx, projectRoot, workerID)", "pulses.record(ctx, projectRoot, workerID, b.recordPulse)", 1},
		}},
		{renewal, "handleRenew", []hardeningProviderEdit{
			{
				"func (b *daemonWorkerBackend) handleRenew(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {",
				"func (b *daemonWorkerBackend) hardeningHandleRenew(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {", 1,
			},
			{
				"ack, err := leaser.RenewLease(ctx, *p.Lease)",
				`started := time.Now()
		ack, err := leaser.RenewLease(ctx, *p.Lease)
		elapsed := time.Since(started)
		// Stderr is captured separately from the framed provider replies.
		_, _ = fmt.Fprintf(os.Stderr, "WH_RENEW_LEASE at=%s elapsed=%s ok=%t worker=%q\n", time.Now().UTC().Format(time.RFC3339Nano), elapsed, err == nil, fixed.workerID)`, 1,
			},
		}},
		{terminal, "handleComplete", []hardeningProviderEdit{
			{
				"func (b *daemonWorkerBackend) handleComplete(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {",
				"func (b *daemonWorkerBackend) hardeningHandleComplete(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {", 1,
			},
			{
				"(*daemonWorkerBackend).handleComplete)",
				"(*daemonWorkerBackend).hardeningHandleComplete)", 1,
			},
			{
				"return fixed.reporter.Complete(ctx, taskID, p.Result)",
				`started := time.Now()
		err := fixed.reporter.Complete(ctx, taskID, p.Result)
		elapsed := time.Since(started)
		// Stderr is captured separately from the framed provider replies.
		_, _ = fmt.Fprintf(os.Stderr, "WH_COMPLETE at=%s elapsed=%s ok=%t worker=%q\n", time.Now().UTC().Format(time.RFC3339Nano), elapsed, err == nil, fixed.workerID)
		return err`, 1,
			},
		}},
	} {
		declaration, err := rewriteHardeningProviderDecl(source, spec.file, spec.name, spec.edits...)
		if err != nil {
			return nil, err
		}
		generated += "\n" + declaration + "\n"
	}

	formatted, err := format.Source([]byte(generated + hardeningProviderDecorators))
	if err != nil {
		return nil, fmt.Errorf("format generated provider fixture: %w", err)
	}
	return formatted, nil
}

const hardeningProviderDecorators = `func hardeningProviderRegister(b *daemonWorkerBackend, pulses *hardeningPulseCoalescer) func(context.Context, json.RawMessage) (json.RawMessage, error) {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		raw, err := b.hardeningHandleRegister(ctx, params, pulses)
		if err != nil {
			return nil, err
		}
		var out coreworker.RegisterResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		out.HeartbeatInterval = 250 * time.Millisecond
		return json.Marshal(out)
	}
}

func hardeningProviderRenew(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		store, ok := b.store.(*sqlite.SQLiteStore)
		if !ok {
			return b.hardeningHandleRenew(ctx, params)
		}
		if _, err := hardeningStat(filepath.Clean(filepath.Join(os.Getenv("WEFT_PROJECT_ROOT"), "native-busy-zero"))); err != nil {
			return b.hardeningHandleRenew(ctx, params)
		}
		if _, err := store.DB().ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
			return nil, err
		}
		defer func() { _, _ = store.DB().ExecContext(context.WithoutCancel(ctx), "PRAGMA busy_timeout=5000") }()
		return b.hardeningHandleRenew(ctx, params)
	}
}

func hardeningProviderComplete(b *daemonWorkerBackend) func(context.Context, json.RawMessage) (json.RawMessage, error) {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return b.hardeningHandleComplete(ctx, params)
	}
}

func init() {
	hardeningRegister = registerHardeningWorker
	hardeningRegistrarBound = true
}
`

// Pin each component without following links, including a directory replaced
// after Git enumerated its children. Nonregular leaves are omitted.
func readHardeningInput(parent int, path string) ([]byte, fs.FileMode, error) {
	const flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW
	if dir, rest, ok := strings.Cut(path, "/"); ok {
		fd, err := unix.Openat(parent, dir, flags|unix.O_DIRECTORY, 0)
		if err != nil {
			return nil, 0, err
		}
		defer func() { _ = unix.Close(fd) }()
		return readHardeningInput(fd, rest)
	}
	var stat unix.Stat_t
	if err := unix.Fstatat(parent, path, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, 0, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, 0, nil
	}
	fd, err := unix.Openat(parent, path, flags|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, 0, err
	}
	data, err := io.ReadAll(file)
	return data, info.Mode().Perm(), err
}

// Only Git's tracked paths are candidates. Never walk the checkout or
// supplement the list with files that might exist only on one machine.
func copyHardeningSource(t *testing.T, root, source string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "ls-files", "-z")
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	paths := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	ignored := make(map[string]bool)
	ignore := exec.CommandContext(t.Context(), "git", "check-ignore", "--no-index", "-z", "--stdin")
	ignore.Dir = root
	ignore.Stdin = bytes.NewReader(raw)
	excluded, ignoreErr := ignore.Output()
	if ignoreErr != nil {
		if exit, ok := ignoreErr.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
			t.Fatal(ignoreErr)
		}
	}
	for _, path := range strings.Split(string(excluded), "\x00") {
		ignored[path] = true
	}
	checkout, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(checkout) }()
	for _, path := range paths {
		if ignored[path] || hardeningCredentialPath(path) || path == "" || strings.HasPrefix(path, ".lane/") || strings.HasPrefix(path, ".weft/") {
			continue
		}
		if !fs.ValidPath(path) {
			t.Fatalf("nonlocal snapshot path %q", path)
		}
		data, mode, err := readHardeningInput(checkout, path)
		if err != nil {
			t.Fatalf("read snapshot input %q: %v", path, err)
		}
		if data == nil {
			continue
		}
		dest := filepath.Join(source, path)
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := hardeningWriteFile(filepath.Clean(dest), data, mode); err != nil {
			t.Fatal(err)
		}
	}
}

func buildHardeningBinaries(t *testing.T, source, outputs string, renewalOnly bool) hardeningBinaries {
	t.Helper()
	defer hardeningPhase(t, "build-total")()
	snapshotDone := hardeningPhase(t, "snapshot-setup")
	copyHardeningSource(t, e2eutil.FindRepoRoot(), source)
	hardeningMutate(t, source)
	generated, err := hardeningProviderSource(os.DirFS(source))
	if err != nil {
		t.Fatal(err)
	}
	providerFile := filepath.Join(source, hardeningProviderDir, "worker_hardening_generated_test.go")
	if err := hardeningWriteFile(filepath.Clean(providerFile), generated, 0600); err != nil {
		t.Fatal(err)
	}
	b := hardeningBinaries{source: source, manifest: filepath.Join(source, "plugins/weft-local/plugin.yaml")}
	snapshotDone()
	b.provider = filepath.Join(outputs, "provider.test")
	hardeningStageRaceProvider(t, source, b.provider)
	before := hardeningSnapshotDigest(t, source)
	t.Logf("immutable snapshot sha256=%x", before)
	for _, entry := range []struct {
		module, pkg, name string
		dest              *string
	}{
		{source, "./plugins/weft-local/pluginserver", "provider.test", &b.provider},
		{source, "./internal/cli", "adapter.test", &b.adapter},
		{source, "./internal/daemon/runcomposition", "start.test", &b.start},
		{source, "./plugins/weft-local/internal/storage/sqlite", "recovery.test", &b.recovery},
		{filepath.Join(source, "core"), "./worker", "core.test", &b.core},
		{source, "", "host", &b.host},
	} {
		if renewalOnly && entry.dest != &b.provider && entry.dest != &b.adapter && entry.dest != &b.core {
			continue
		}
		buildDone := hardeningPhase(t, "build-"+entry.name)
		path := filepath.Join(outputs, entry.name)
		if entry.name == "host" {
			if err := e2ehost.BuildBinary(t.Context(), entry.module, path, nil, "-race", "-trimpath", "-buildvcs=false"); err != nil {
				t.Fatal(err)
			}
		} else {
			hardeningGo(t, entry.module, entry.pkg, path)
		}
		buildDone()
		metadata, err := buildinfo.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		race, trimmed := false, false
		for _, setting := range metadata.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				race = true
			}
			if setting.Key == "-trimpath" && setting.Value == "true" {
				trimmed = true
			}
		}
		if !race {
			t.Fatalf("child %s is not race-linked", entry.name)
		}
		if !trimmed {
			t.Fatalf("child %s was built without -trimpath", entry.name)
		}
		bytes, err := hardeningReadFile(filepath.Clean(path))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("race artifact %s sha256=%x", entry.name, sha256.Sum256(bytes))
		if err := os.Chmod(path, 0500); err != nil {
			t.Fatal(err)
		}
		*entry.dest = path
		if entry.name != "host" {
			identity := "TestWorkerHardeningDecodedAdapterFixture"
			if entry.name == "provider.test" {
				identity = "TestWorkerHardeningNativeProviderFixture"
			}
			if entry.name == "recovery.test" {
				identity = "TestWorkerHardeningRecoveryCompanion"
			}
			if entry.name == "start.test" {
				identity = "TestWorkerHardeningStartCompanion"
			}
			if entry.name == "core.test" {
				identity = "TestWorkerHardeningRenewalCompanion"
			}
			warm := exec.CommandContext(t.Context(), path, "-test.list=^"+identity+"$")
			warm.Dir = outputs
			if out, err := warm.CombinedOutput(); err != nil || !strings.Contains(string(out), identity) {
				t.Fatalf("race helper identity/prewarm %s: %v %s", entry.name, err, out)
			}
		}
	}
	if after := hardeningSnapshotDigest(t, source); after != before {
		t.Fatal("private source snapshot changed during compilation")
	}
	return b
}

// Copy the bounded embedded asset set, then bind its executable to the selected
// race fixture as well. This prevents a plain bundled provider from becoming a
// fallback Go child. Credentials and arbitrary ignored checkout files are never
// considered staging inputs.
func hardeningStageRaceProvider(t *testing.T, source, provider string) {
	t.Helper()
	base := filepath.Join(source, "internal/plugin/bundled")
	if err := fs.WalkDir(bundled.FS, "staged", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dest := filepath.Join(base, path)
		if entry.IsDir() {
			return os.MkdirAll(dest, 0700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("nonregular embedded asset")
		}
		data, err := bundled.FS.ReadFile(path)
		if err != nil {
			return err
		}
		return hardeningWriteFile(filepath.Clean(dest), data, 0600)
	}); err != nil {
		t.Fatal(err)
	}
	data, err := hardeningReadFile(filepath.Clean(filepath.Join(source, "plugins/weft-local/plugin.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\numask 077\nexport GO_WORKER_HARDENING_PROVIDER_ACTIVE=1\n[ -n \"$WEFT_PROJECT_ROOT\" ] || exit 125\n'" + strings.ReplaceAll(provider, "'", "'\\''") + "' -test.run='^TestWorkerHardeningNativeProviderFixture$' -test.count=1\nrc=$?\nprintf '%s\\n' \"$rc\" >> \"$WEFT_PROJECT_ROOT/native-provider-exits\"\nexit \"$rc\"\n"
	binary := filepath.Join(base, "staged", manifest.Name, manifest.Binary)
	executableRoot, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = executableRoot.Close() }() // The executable write result is checked below.
	relativeBinary, err := filepath.Rel(base, binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := executableRoot.MkdirAll(filepath.Dir(relativeBinary), 0700); err != nil {
		t.Fatal(err)
	}
	if err := executableRoot.WriteFile(relativeBinary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	inventoryRoot, err := os.OpenRoot(filepath.Clean(base))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inventoryRoot.Close() }() // Read-only root cleanup does not affect inventory content.
	inventory := bundled.Manifest{}
	if err := filepath.WalkDir(filepath.Join(base, "staged"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("nonregular staged asset")
		}
		relative, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		data, err := inventoryRoot.ReadFile(relative)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		inventory.Entries = append(inventory.Entries, bundled.Entry{Path: filepath.ToSlash(relative), SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sum)})
		inventory.AggregateSizeBytes += int64(len(data))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Slice(inventory.Entries, func(i, j int) bool { return inventory.Entries[i].Path < inventory.Entries[j].Path })
	encoded, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Clean(filepath.Join(base, "inventory.json")), encoded, 0600); err != nil {
		t.Fatal(err)
	}
}

func hardeningSnapshotDigest(t *testing.T, root string) [32]byte {
	t.Helper()
	files, err := os.OpenRoot(filepath.Clean(root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }() // Read-only root cleanup does not affect the digest.
	digest := sha256.New()
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("snapshot contains a nonregular file")
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := files.ReadFile(relative)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(digest, "%d:%s:%d:", len(relative), relative, len(data)); err != nil {
			return err
		}
		_, err = digest.Write(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var out [32]byte
	copy(out[:], digest.Sum(nil))
	return out
}

// Deny credential-shaped paths before stat or read, independently of ignore rules.
func hardeningCredentialPath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		part = strings.ToLower(part)
		if part == ".gcloud" || part == ".aws" || part == ".ssh" || part == "credentials.json" || part == ".env" || strings.HasPrefix(part, ".env.") || strings.HasSuffix(part, "-sa-key.json") || strings.HasPrefix(part, "service-account") {
			return true
		}
	}
	return false
}
