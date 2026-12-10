//go:build unix

package cliartifact

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
)

type bR25Collector struct{ evidence *execproc.ProcessEvidence }

func (*bR25Collector) Register(context.Context, string) error { return nil }
func (c *bR25Collector) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	snapshot := execproc.SnapshotProcessEvidence(e)
	c.evidence = &snapshot
	return nil
}

type bR25AdmissionReceipt struct {
	Role, Pool, Nonce, GuardSHA, BinarySHA string
	LimitSeconds                           float64
}

func bR25Admission(role string, a bAdmission) bR25AdmissionReceipt {
	return bR25AdmissionReceipt{Role: role, Pool: a.Pool, Nonce: a.Nonce, GuardSHA: bytesDigest(a.Guard), BinarySHA: a.ExpectedBinary, LimitSeconds: a.Limit.Seconds()}
}

type bR25Receipt struct {
	Case, Route, Owner, OwnerSHA, OverlaySHA, LauncherSHA string
	Poison, GOROOT                                        string
	Args                                                  []string
	EventStreamAccepted                                   bool
	RootResult                                            string
	CompileSeconds, RunSeconds, TotalSeconds              float64
	Ordering                                              []json.RawMessage
	OverlayProof                                          []json.RawMessage
	Drain                                                 *execproc.ProcessEvidence
	Admissions                                            []bR25AdmissionReceipt
	EntryTickets                                          map[string]int
	GuardedTeardown, Reaped                               bool
	ValidationAccepted, PoisonMarker                      bool
	GuardianEntries                                       int
}

func bR25Emit(t *testing.T, r bR25Receipt) {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("R25_RECEIPT " + string(raw))
}

func bR25OwnerRun(t *testing.T, scenario string, poison bAdmission, c BuildContext) (outcome bR25OwnerOutcome, infra error) {
	t.Helper()
	fail := func(output string, err error) (bR25OwnerOutcome, error) { return bR25OwnerOutcome{Output: output}, err }
	probe := bNewAdmission(t, "processtest")
	root, err := filepath.EvalSymlinks(artifacts.root)
	if err != nil {
		t.Fatal(err)
	}
	overlay := map[string][]byte{filepath.Join(root, "internal/cli/processtest/p2_b_owner_test.go"): []byte(bMergedOwnerProbe), filepath.Join(root, "internal/cli/processtest/p2_b_guard_test.go"): probe.Guard}
	keys := []string{}
	for key := range overlay {
		keys = append(keys, key)
	}
	if err = bR25CheckFixtureAdditions(root, keys); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	owned, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owned.Close() }()
	replacements := map[string]string{}
	expected := map[string]string{}
	for key, raw := range overlay {
		base := filepath.Base(key)
		if err = owned.WriteFile(base, raw, 0600); err != nil {
			t.Fatal(err)
		}
		replacements[key] = filepath.Join(dir, base)
		expected[key] = bytesDigest(raw)
	}
	raw, err := json.Marshal(struct{ Replace map[string]string }{replacements})
	if err != nil {
		t.Fatal(err)
	}
	if err = owned.WriteFile("overlay.json", raw, 0600); err != nil {
		t.Fatal(err)
	}
	args := bR25Args(filepath.Join(dir, "overlay.json"))
	if err = bR25CheckRecipe(root, args, overlay, probe.Guard); err != nil {
		t.Fatal(err)
	}
	for _, flag := range append(append([]string{}, c.CompilerEnvironmentFlags...), c.CompilerFlags...) {
		if strings.HasPrefix(flag, "-overlay=") || strings.HasPrefix(flag, "-modfile=") {
			t.Fatal("r25_refused: unexpected parent overlay or modfile")
		}
	}
	ownerSHA := c.Inputs[c.GoShim]
	if ownerSHA == "" {
		t.Fatal("r25_refused: missing captured owner")
	}
	if _, err = verifiedDigests.digest(c.GoShim, ownerSHA); err != nil {
		t.Fatal(err)
	}
	if _, err = readGoOwnerBinding(c.GoShim, ownerSHA); err != nil {
		t.Fatal(err)
	}
	ownerRoot, err := privateGoDirectory(filepath.Dir(c.GoShim))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := ownerRoot.ReadFile(goBindingFile)
	_ = ownerRoot.Close()
	if err != nil {
		t.Fatal(err)
	}
	launcher := bNewAdmission(t, "main")
	source := bR25LauncherSource(c.GoShim, ownerSHA, binding, args)
	if err = bR25CheckLauncher(source, c.GoShim, ownerSHA, binding, args); err != nil {
		t.Fatal(err)
	}
	// The owner stays unchanged; only the independently guarded fixed-argv entry
	// fixture is built by the existing artifact compiler.
	launcherOverlay := map[string][]byte{"tools/cli-test-build-context/main.go": source, "tools/cli-test-build-context/p2_fixture_entry_guard.go": launcher.Guard}
	launcher = bR25CompileLauncher(t, launcher, launcherOverlay, source)
	env := bR25LaunchEnvironment(CompilerEnvironment(), scenario, filepath.Dir(poison.Binary), c.BuildEnvironment["GOROOT"], t.TempDir())
	env = replaceEnv(env, shimEnv, c.GoShim)
	env = replaceEnv(env, realGoEnv, c.Go)
	env = replaceEnv(env, "GO_WEFT_P2_POISON_HIT", filepath.Join(poison.Pool, "poison-hit"))
	expectedJSON, _ := json.Marshal(expected)
	env = replaceEnv(env, "GO_WEFT_P2_R25_OVERLAY", string(expectedJSON))
	receipt := bR25Receipt{Case: scenario, Route: "owner-test", Poison: filepath.Dir(poison.Binary), GOROOT: c.BuildEnvironment["GOROOT"], Owner: c.GoShim, OwnerSHA: ownerSHA, OverlaySHA: bytesDigest(raw), LauncherSHA: launcher.ExpectedBinary, Args: args}
	defer func() { outcome.Receipt = receipt; bR25Emit(t, receipt) }()
	if err = probe.check(true); err != nil {
		t.Fatal(err)
	}
	if err = poison.check(true); err != nil {
		t.Fatal(err)
	}
	if err = launcher.check(true); err != nil {
		t.Fatal(err)
	}
	receipt.Admissions = []bR25AdmissionReceipt{bR25Admission("launcher", launcher), bR25Admission("probe", probe), bR25Admission("guardian", poison)}
	admissionJSON, _ := json.Marshal(receipt.Admissions)
	t.Log("R25_ADMISSION " + string(admissionJSON))
	started := time.Now()
	observed, observeErr := bR25Observed(t, launcher, env)
	stdout, stderr, runErr, drain, guarded, reaped := observed.Stdout, observed.Stderr, observed.ProcessFailure, observed.Drain, observed.Guarded, observed.Reaped
	receipt.TotalSeconds = time.Since(started).Seconds()
	receipt.EntryTickets = map[string]int{}
	for _, admitted := range []struct {
		role string
		a    bAdmission
	}{{"launcher", launcher}, {"probe", probe}, {"guardian", poison}} {
		pool, e := os.OpenRoot(admitted.a.Pool)
		if e != nil {
			t.Fatal(e)
		}
		count := 0
		for n := 0; n < 4; n++ {
			_, e = pool.Stat(fmt.Sprintf("entry-%d", n))
			if e == nil {
				count++
			} else if !os.IsNotExist(e) {
				_ = pool.Close()
				t.Fatal(e)
			}
		}
		_ = pool.Close()
		receipt.EntryTickets[admitted.role] = count
	}

	receipt.Drain = drain
	receipt.GuardedTeardown = guarded
	receipt.Reaped = reaped
	marker, entries, poisonErr := bR25ReadPoison(poison)
	receipt.PoisonMarker = marker
	receipt.GuardianEntries = entries
	if observeErr != nil {
		return fail(string(stdout)+stderr, observeErr)
	}
	if poisonErr != nil {
		return fail(string(stdout)+stderr, poisonErr)
	}
	stream, err := bR25Events(stdout)
	if err != nil {
		return fail(string(stdout)+stderr, err)
	}
	receipt.EventStreamAccepted = true
	receipt.RootResult = stream.RootResult
	receipt.CompileSeconds = stream.RootStart.Sub(started).Seconds()
	receipt.RunSeconds = stream.RootEnd.Sub(stream.RootStart).Seconds()
	if receipt.CompileSeconds < 0 || receipt.RunSeconds < 0 || stream.RootStart.IsZero() || stream.RootEnd.IsZero() {
		return fail(stream.Output, bRefusal("r25 missing duration evidence"))
	}
	for _, line := range strings.Split(stream.Output, "\n") {
		for _, tag := range []string{"R25_ORDERING ", "R25_OVERLAY_PROOF "} {
			if at := strings.Index(line, tag); at >= 0 {
				value := json.RawMessage(line[at+len(tag):])
				if !json.Valid(value) {
					return fail(stream.Output, bRefusal("r25 malformed probe receipt"))
				}
				if tag == "R25_ORDERING " {
					receipt.Ordering = append(receipt.Ordering, value)
				} else {
					if err = bR25OverlayReceipt(value, expected); err != nil {
						return fail(stream.Output, err)
					}
					receipt.OverlayProof = append(receipt.OverlayProof, value)
				}
			}
		}
	}
	if err = bR25CheckDrain(drain, guarded, reaped); err != nil {
		return fail(stream.Output, err)
	}
	if receipt.TotalSeconds > launcher.Limit.Seconds() {
		return fail(stream.Output, bRefusal("r25 owner deadline exceeded"))
	}
	if err = bR25VerifyOrdering(receipt); err != nil {
		return fail(stream.Output, err)
	}
	if runErr == nil && stream.RootResult != "pass" {
		return fail(stream.Output, bRefusal("r25 root did not pass"))
	}
	if runErr == nil && !strings.HasPrefix(scenario, "r25_") && len(receipt.OverlayProof) == 0 {
		return fail(stream.Output, bRefusal("r25 missing inherited overlay proof"))
	}
	if runErr == nil || scenario == "r25_necessity" {
		if err = bR25CheckGreenPoison(marker, entries); err != nil {
			return fail(stream.Output, err)
		}
	}
	receipt.ValidationAccepted = true
	return bR25OwnerOutcome{Output: stream.Output + stderr, ProcessFailure: runErr}, nil
}

func bR25CompileLauncher(t *testing.T, a bAdmission, overlay map[string][]byte, source []byte) bAdmission {
	t.Helper()
	if len(overlay) != 2 || !bytes.Equal(overlay["tools/cli-test-build-context/main.go"], source) || !bytes.Equal(overlay["tools/cli-test-build-context/p2_fixture_entry_guard.go"], bGuardBytes("main", a.Pool, a.Nonce)) {
		t.Fatal("r25_refused: launcher recipe")
	}
	if err := a.check(true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	binary, err := BuildArtifactEnvironment(ctx, "./tools/cli-test-build-context", []string{"build", "-p", "1"}, overlay, nil, CompilerEnvironment())
	if err != nil {
		t.Fatal(err)
	}
	a.Binary = binary
	raw, err := bReadFixture(binary)
	if err != nil {
		t.Fatal(err)
	}
	a.ExpectedBinary = bytesDigest(raw)
	if err = a.check(true); err != nil {
		t.Fatal(err)
	}
	return a
}

type bR25Observation struct {
	Stdout          []byte
	Stderr          string
	Drain           *execproc.ProcessEvidence
	Guarded, Reaped bool
	ProcessFailure  error
}

func bR25Observed(t *testing.T, a bAdmission, env []string) (result bR25Observation, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), a.Limit)
	defer cancel()
	collector := &bR25Collector{}
	ctx = execproc.WithProcessIdentityProbe(ctx, procidentity.ExecutionProbe{})
	ctx = execproc.WithProcessEvidenceCollector(ctx, collector)
	cmd := exec.CommandContext(ctx, a.Binary)
	cmd.Env = env
	cmd.Dir = artifacts.root
	execproc.ConfigureCommand(cmd, execproc.EngineTermination)
	cmd.WaitDelay = execproc.StdioWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = execproc.StartObserved(ctx, cmd); err != nil {
		return result, err
	}
	result.ProcessFailure = execproc.WaitObserved(ctx, cmd)
	result.Stdout = stdout.Bytes()
	result.Stderr = stderr.String()
	result.Drain = collector.evidence
	result.Guarded = true
	result.Reaped = true
	// Final drain receipt is authoritative. No signal or Cancel follows this join.
	return result, nil
}

func bR25CheckDrain(drain *execproc.ProcessEvidence, killed, reaped bool) error {
	if drain == nil || !drain.Joined || !drain.DrainKnown || drain.Leader.Birth == "" || !killed || !reaped {
		return bRefusal("r25 unproven drain")
	}
	return nil
}
