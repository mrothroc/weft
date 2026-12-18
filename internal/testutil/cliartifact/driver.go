package cliartifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

const attestEnv = "GO_WEFT_CLI_DRIVER_ATTEST"

// Completion proves the command scope and artifact key owner have initialized
// under the compiled handoff of this process. It carries no source proof.
var initializedDriverScope atomic.Pointer[goCommandScope]

func CLIExecutable() (string, error) {
	return recordAcquisition(entryCLIExecutable, Default, func() (string, error) {
		return acquireCLIDriver(context.Background(), Default, nil, artifacts.env)
	})
}

// RunCLICompile retains the non-context command's bounded acquisition lifetime.
func RunCLICompile(cmd *exec.Cmd, kind DriverDelta) ([]byte, error) {
	return RunCLICompileContext(context.Background(), cmd, kind)
}

// RunCLICompileContext carries cancellation explicitly; exec.Cmd hides the
// context supplied to CommandContext. Both entries use the same artifact owner.
func RunCLICompileContext(ctx context.Context, cmd *exec.Cmd, kind DriverDelta) ([]byte, error) {
	if ctx == nil {
		return nil, unsupported("missing driver compile context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateOwnedGoCommand(cmd); err != nil {
		return nil, err
	}
	args := cmd.Args
	// These are the two frozen fault-builder command shapes, not another flag parser.
	if len(args) < 6 || args[1] != "test" || args[len(args)-3] != "-o" || args[len(args)-1] != "./internal/cli" {
		return nil, unsupported("undeclared CLI source delta command")
	}
	dir, err := filepath.Abs(cmd.Dir)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(artifacts.root)
	if err != nil {
		return nil, err
	}
	if dir != root {
		return nil, unsupported("CLI source delta command outside repository")
	}
	env := cmd.Env
	if env == nil {
		env = artifacts.env
	}
	flags, _, err := classifyFlags(args[2 : len(args)-3])
	if err != nil {
		return nil, err
	}
	path, err := recordAcquisition(entryCompile, kind, func() (string, error) { return acquireCLIDriver(ctx, kind, flags, env) })
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	output := sharedCompileOutputPath(dir, args[len(args)-2])
	if err = copyVerifiedDriver(path, output); err != nil {
		return nil, err
	}
	return nil, nil
}

type driverCompiler func(context.Context, string, []string, map[string][]byte, []string, []string) (string, error)

// driverBuildCompiler is the single compile boundary. It is a variable only so
// a unit test can drive the compile phase without a real toolchain; production
// always compiles through the artifact cache.
var driverBuildCompiler driverCompiler = buildArtifactEnvironment

func compileDriverArtifact(ctx context.Context, p driverPlan, compile driverCompiler) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return compile(ctx, "./internal/cli", p.Flags, p.Overlay, nil, p.Environment)
}

// The fixed phase vocabulary and order a driver build bound can expire in.
// Diagnostics carry names and milliseconds only: never a path, environment
// value, flag or command line.
const (
	driverPhaseEnvironment = "environment"
	driverPhaseInputs      = "inputs"
	driverPhaseFlightWait  = "flight_wait"
	driverPhaseSource      = "source"
	driverPhaseGoLock      = "go_lock"
	driverPhaseCompile     = "compile"
	driverPhaseVerify      = "verify"
	driverPhaseAttest      = "attest"
	driverPhaseList        = "list"
	driverPhasePublish     = "publish"
)

var driverBuildPhaseOrder = []string{
	driverPhaseEnvironment, driverPhaseInputs, driverPhaseFlightWait,
	driverPhaseSource, driverPhaseGoLock, driverPhaseCompile,
	driverPhaseVerify, driverPhaseAttest, driverPhaseList, driverPhasePublish,
}

type driverBuildTimer struct {
	elapsed map[string]time.Duration
	current string
	started time.Time
}

func newDriverBuildTimer() *driverBuildTimer {
	return &driverBuildTimer{elapsed: make(map[string]time.Duration, len(driverBuildPhaseOrder))}
}

func (t *driverBuildTimer) enter(phase string) {
	now := time.Now()
	if t.current != "" {
		t.elapsed[t.current] += now.Sub(t.started)
	}
	t.current = phase
	t.started = now
}

func (t *driverBuildTimer) finish() {
	if t.current == "" {
		return
	}
	t.elapsed[t.current] += time.Since(t.started)
	t.current = ""
}

// driverBuildBoundError names the phase running when the bounded context is
// done and reports the elapsed milliseconds of every reached phase, in fixed
// order. Any other error is returned unchanged, and the original error stays
// reachable through errors.Is and errors.As.
func driverBuildBoundError(ctx context.Context, timer *driverBuildTimer, err error) error {
	if err == nil || ctx.Err() == nil {
		return err
	}
	phase := timer.current
	if phase == "" {
		phase = driverPhaseEnvironment
	}
	timer.finish()
	var b strings.Builder
	fmt.Fprintf(&b, "driver build bound expired in phase=%s:", phase)
	for _, name := range driverBuildPhaseOrder {
		elapsed, ok := timer.elapsed[name]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, " %s=%dms", name, elapsed.Milliseconds())
	}
	return fmt.Errorf("%s: %w", b.String(), err)
}

func acquireCLIDriver(ctx context.Context, kind DriverDelta, fixtureFlags, environment []string) (_ string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c, err := readBuildHandoff()
	if err != nil {
		return "", err
	}
	scope := initializedDriverScope.Load()
	deferSource := requireVerifiedContent() && scope != nil && scope == commandScope
	if err = validateBuildInputs(c, compiledBuildContext, !deferSource); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	timer := newDriverBuildTimer()
	defer func() { err = driverBuildBoundError(ctx, timer, err) }()
	timer.enter(driverPhaseEnvironment)
	if deferSource {
		environment, err = driverEnvironmentForScope(c, environment, scope)
	} else {
		environment, err = driverCommandEnvironment(ctx, c, environment)
	}
	if err != nil {
		return "", err
	}
	timer.enter(driverPhaseInputs)
	p, err := prepareDriverInputs(c, kind, fixtureFlags, environment)
	if err != nil {
		return "", err
	}
	key := artifactKeyEnvironment("./internal/cli", p.Flags, p.Overlay, nil, p.Environment)
	recipePath := filepath.Join(artifacts.dir, "driver-recipe-"+key+".json")
	p.Environment = replaceEnv(p.Environment, recipeEnv, recipePath)
	var stamp string
	var published driverProofContent
	timer.enter(driverPhaseFlightWait)
	binary, err := artifacts.proofs.acquireWithContent(ctx, key, func(path string) bool {
		current, err := proofFileStamp(path, recipePath, path+".verified.json")
		return proofStampMatches(stamp, current, err)
	}, func() (string, error) {
		if deferSource {
			timer.enter(driverPhaseSource)
			if sourceErr := validateSourceOnce(c); sourceErr != nil {
				return "", sourceErr
			}
		}
		timer.enter(driverPhaseGoLock)
		if err = waitGo(); err != nil {
			return "", err
		}
		timer.enter(driverPhaseCompile)
		binary, err := compileDriverArtifact(ctx, p, driverBuildCompiler)
		if err != nil {
			if canceled := ctx.Err(); canceled != nil {
				return "", canceled
			}
			return "", err
		}
		if err = ctx.Err(); err != nil {
			return "", err
		}
		timer.enter(driverPhaseVerify)
		before, err := proofFileStamp(binary, recipePath)
		if err != nil {
			return "", err
		}
		actual, err := fileDigest(binary)
		if err != nil {
			return "", err
		}
		receipt, receiptBytes, err := readCompileReceipt(recipePath)
		if err != nil {
			return "", err
		}
		executed := append(append([]string(nil), p.Flags...), "-overlay", filepath.Join(filepath.Dir(binary), "overlay.json"), "-o", binary, "./internal/cli")
		if err = verifyCompileReceipt(c, receipt, artifacts.root, p.Environment, executed, actual); err != nil {
			return "", err
		}
		if receipt.Effective == nil {
			return "", unsupported("missing effective driver receipt")
		}
		if err = verifyEffectiveDriverInputs(p.Inputs, *receipt.Effective); err != nil {
			return "", err
		}
		timer.enter(driverPhaseAttest)
		preflight := exec.CommandContext(ctx, binary, "-test.run=^$")
		preflight.Dir = filepath.Join(c.Root, "internal/cli")
		preflight.Env = replaceEnv(p.Environment, attestEnv, "1")
		proofMetrics.attests.Add(1)
		raw, err := driverProbeOutput(preflight, "driver attestation")
		if err != nil {
			return "", err
		}
		var a driverEvidence
		if err = json.Unmarshal(raw, &a); err != nil {
			return "", err
		}
		if err = verifyDriverMode(c, a.DriverAttestation); err != nil {
			return "", err
		}
		if a.ExecutableSHA != actual {
			return "", unsupported("attested executable bytes differ")
		}
		if err = verifyDeltaAttestation(p.Inputs, a.Delta); err != nil {
			return "", err
		}
		timer.enter(driverPhaseList)
		listing := exec.CommandContext(ctx, binary, "-test.list=.*")
		listing.Dir = filepath.Join(c.Root, "internal/cli")
		listing.Env = p.Environment
		proofMetrics.lists.Add(1)
		listed, err := driverProbeOutput(listing, "driver child inventory")
		if err != nil {
			return "", err
		}
		if err = validateChildList(string(listed), driverChildren()); err != nil {
			return "", err
		}
		timer.enter(driverPhasePublish)
		verified, err := json.Marshal(verifiedDriver{Recipe: receipt, ContextDigest: contextDigest(c), SourceSHA: c.SourceSHA, RecipeSHA: bytesDigest(receiptBytes), Attestation: a.DriverAttestation, Inputs: p.Inputs, DeltaAttestation: a.Delta, ReceiptPath: recipePath})
		if err != nil {
			return "", err
		}
		after, err := proofFileStamp(binary, recipePath)
		if err != nil {
			return "", err
		}
		if before != after {
			return "", unsupported("driver changed during verification")
		}
		proofMetrics.sidecars.Add(1)
		err = writeDriverSidecar(binary, verified)
		if err != nil {
			return "", err
		}
		published = driverProofContent{
			executablePath: binary,
			recipePath:     recipePath,
			sidecarPath:    binary + ".verified.json",
			executableSHA:  actual,
			recipeSHA:      bytesDigest(receiptBytes),
			sidecarSHA:     bytesDigest(verified),
		}
		if requireVerifiedContent() && !published.matches() {
			return "", unsupported("driver proof changed during verification")
		}
		stamp, err = proofFileStamp(binary, recipePath, binary+".verified.json")
		if err != nil {
			return "", err
		}
		return binary, nil
	}, func(string) *driverProofContent {
		return &published
	}, true)
	if err != nil {
		return "", err
	}
	// Every caller, including a waiter, checks current source before returning.
	if err = validateBuildContext(c, compiledBuildContext); err != nil {
		artifacts.proofs.discard(key)
		return "", err
	}
	if requireVerifiedContent() {
		initializedDriverScope.Store(commandScope)
	}
	return binary, nil
}

func writeDriverSidecar(binary string, raw []byte) error {
	root, err := os.OpenRoot(filepath.Dir(binary))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(binary) + ".verified.json"
	temporary := name + ".tmp"
	defer func() { _ = root.Remove(temporary) }()
	if err = root.WriteFile(temporary, raw, 0600); err != nil {
		return err
	}
	return root.Rename(temporary, name)
}
func copyVerifiedDriver(source, output string) error {
	raw, err := readSelectedInput(source)
	if err != nil {
		return err
	}
	proof, err := readSelectedInput(source + ".verified.json")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(output))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(output)
	if err = execproc.WriteExecutableIn(root, name, raw, 0700); err != nil {
		return err
	}
	if err = root.WriteFile(name+".verified.json", proof, 0600); err != nil {
		_ = root.Remove(name)
		return err
	}
	return nil
}
func verifyCLIOverride(c BuildContext, path string) error {
	return verifyCLIOverrideAt(c, path, artifacts.dir)
}
func verifyCLIOverrideAt(c BuildContext, path, artifactRoot string) error {
	raw, err := readSelectedInput(path + ".verified.json")
	if err != nil {
		return unsupported("unattested CLI override: " + err.Error())
	}
	var v verifiedDriver
	if err = json.Unmarshal(raw, &v); err != nil {
		return err
	}
	hash, err := fileDigest(path)
	if err != nil {
		return err
	}
	if v.ContextDigest != contextDigest(c) || v.SourceSHA != c.SourceSHA {
		return unsupported("CLI override context or source mismatch")
	}
	if hash != v.Recipe.ExecutableSHA || hash != v.Attestation.ExecutableSHA {
		return unsupported("CLI override executable changed")
	}
	if artifactRoot == "" || filepath.Clean(v.ReceiptPath) != filepath.Join(artifactRoot, filepath.Base(v.ReceiptPath)) {
		return unsupported("CLI override receipt outside artifact root")
	}
	receipt, receiptBytes, err := readCompileReceipt(v.ReceiptPath)
	if err != nil {
		return err
	}
	recipe, err := json.Marshal(v.Recipe)
	if err != nil {
		return err
	}
	actualRecipe, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if bytesDigest(receiptBytes) != v.RecipeSHA || string(recipe) != string(actualRecipe) {
		return unsupported("CLI override recipe changed")
	}
	if receipt.ProgramSHA != c.GoSHA || v.Inputs.ContextDigest != contextDigest(c) {
		return unsupported("CLI override compiler or context mismatch")
	}
	if v.Recipe.Effective == nil {
		return unsupported("missing effective driver receipt")
	}
	if err = verifyEffectiveDriverInputs(v.Inputs, *v.Recipe.Effective); err != nil {
		return err
	}
	if err = verifyDriverMode(c, v.Attestation); err != nil {
		return err
	}
	return verifyDeltaAttestation(v.Inputs, v.DeltaAttestation)
}
func RequiredCLIOverride(t *testing.T, path string) string {
	t.Helper()
	c, err := loadBuildContext()
	if err == nil {
		err = verifyCLIOverride(c, path)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}
func RequiredCLIExecutable(t *testing.T) string {
	t.Helper()
	path, err := CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}
func attestDriver() error {
	c, err := loadBuildContext()
	if err != nil {
		return err
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	hash, err := fileDigest(path)
	if err != nil {
		return err
	}
	a := DriverAttestation{Toolchain: runtime.Version(), TagProbe: compiledTagProbe, Digest: compiledBuildContext, ExecutableSHA: hash, Race: compiledRace, CoverMode: testing.CoverMode()}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return unsupported("runtime build information unavailable")
	}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "-tags":
			a.Tags = setting.Value
		case "-gcflags":
			a.GCFlags = setting.Value
		}
	}
	if err = verifyDriverMode(c, a); err != nil {
		return err
	}
	delta, err := observedDeltaEvidence()
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(driverEvidence{DriverAttestation: a, Delta: delta})
}

func driverProbeOutput(cmd *exec.Cmd, label string) ([]byte, error) {
	raw, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			const limit = 4096
			stderr := strings.TrimSpace(string(exit.Stderr))
			if len(stderr) > limit {
				stderr = stderr[:limit]
			}
			return nil, fmt.Errorf("%s: %w: %s", label, err, stderr)
		}
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return raw, nil
}
