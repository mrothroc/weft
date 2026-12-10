package profiletest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"

	"wefthq.dev/weft/core/execproc"
)

const OwnerBuildEnv = "GO_WEFT_TEST_M0_OWNER_BUILD"

type OwnerBuildSpec struct {
	Root, Output, Overlay, Fault, Target string
	Flags                                []string
}

func ownerHelperFlags(settings []debug.BuildSetting) ([]string, error) {
	race, tags := "false", ""
	for _, setting := range settings {
		switch setting.Key {
		case "-gcflags", "-asmflags", "-ldflags":
			return nil, fmt.Errorf("owner helper setup rejects compiler flag %s", setting.Key)
		case "-race":
			if setting.Value != "true" && setting.Value != "false" {
				return nil, errors.New("owner helper race mode invalid")
			}
			race = setting.Value
		case "-tags":
			tags = setting.Value
		}
	}
	flags := []string{"test", "-c", "-p", "1", "-race=" + race}
	values := strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	slices.Sort(values)
	values = slices.Compact(values)
	if len(values) > 0 {
		flags = append(flags, "-tags="+strings.Join(values, ","))
	}
	return flags, nil
}
func ownerLegacyChild(args []string, getenv func(string) string) bool {
	selector := ""
	for i, arg := range args {
		if strings.HasPrefix(arg, "-test.run=") {
			selector = strings.TrimPrefix(arg, "-test.run=")
		}
		if arg == "-test.run" && i+1 < len(args) {
			selector = args[i+1]
		}
	}
	if selector == "^TestM0CohortChildProcess$" && getenv("COHORT_TEST_DIRECTORY") != "" {
		return true
	}
	marker := ""
	switch selector {
	case "^TestM0ProjectCensusNativeChild$":
		marker = "m0-native-child"
	case "^TestM0TwoRuntimeEnrollmentHelper$":
		marker = "m0-late-enrollment"
	case "^TestM0HandoffProviderProcess$":
		for _, arg := range args {
			if arg == "m0-handoff-park" {
				return true
			}
		}
		marker = "m0-handoff-provider"
	case "^TestM0OwnerProfilesProviderChild$":
		marker = "m0-owner-profile-provider"
	}
	if marker == "" {
		return false
	}
	for _, arg := range args {
		if arg == marker {
			return true
		}
	}
	return false
}
func ownerReadOverlay(path string) (map[string][]byte, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config struct{ Replace map[string]string }
	if err = json.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	result := map[string][]byte{}
	for source, replacement := range config.Replace {
		if !filepath.IsAbs(source) || !filepath.IsAbs(replacement) {
			return nil, errors.New("owner helper overlay paths must be absolute")
		}
		info, e := os.Lstat(replacement)
		if e != nil {
			return nil, e
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("owner helper overlay replacement is not regular")
		}
		result[source], err = os.ReadFile(replacement)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}
func ownerSetupTrace(stage string) {
	if path := os.Getenv("GO_WEFT_TEST_M0_SETUP_TRACE"); path != "" {
		root, err := os.OpenRoot(filepath.Dir(path))
		if err != nil {
			return
		}
		defer func() { _ = root.Close() }()
		file, err := pathutil.OpenOrCreateRootFile(root, filepath.Base(path), os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			_, _ = fmt.Fprintln(file, stage)
			_ = file.Close()
		}
	}
}
func OwnerRepoRoot() (string, error) {
	ownerSetupTrace("root")
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("owner helper source location unavailable")
	}
	for root := filepath.Dir(file); ; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
			return root, nil
		}
		if filepath.Dir(root) == root {
			return "", errors.New("owner helper repository root unavailable")
		}
	}
}
func ownerBuildChild(raw string) int {
	var cfg OwnerBuildSpec
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if cfg.Fault == "stall" {
		fmt.Fprintln(os.Stderr, "owner helper setup stalled")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 1
	}
	if !filepath.IsAbs(cfg.Root) || !filepath.IsAbs(cfg.Output) {
		fmt.Fprintln(os.Stderr, "owner helper build paths invalid")
		return 1
	}
	return cliartifact.Run(cfg.Root, func() int {
		ownerSetupTrace("compiler")
		overlay, err := ownerReadOverlay(cfg.Overlay)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		target := cfg.Target
		if target == "" {
			target = "./plugins/weft-local/maintenancecompose"
		}
		binary, err := cliartifact.BuildArtifact(context.Background(), target, cfg.Flags, overlay, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		raw, err := os.ReadFile(binary)
		if err == nil {
			directory, openErr := os.OpenRoot(filepath.Dir(cfg.Output))
			if openErr != nil {
				err = openErr
			} else {
				err = directory.WriteFile(filepath.Base(cfg.Output), raw, 0700)
				_ = directory.Close()
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	})
}

type ownerSetupOutput struct {
	mu   sync.Mutex
	data []byte
}

func (o *ownerSetupOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(o.data) < 32768 {
		o.data = append(o.data, p[:min(n, 32768-len(o.data))]...)
	}
	return n, nil
}
func OwnerRunBuild(ctx context.Context, cfg OwnerBuildSpec, limit time.Duration, started func(*exec.Cmd)) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^$")
	cmd.Env = append(os.Environ(), OwnerBuildEnv+"="+string(raw))
	cmd.Dir = cfg.Root
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var output ownerSetupOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Start(); err != nil {
		_ = input.Close()
		return err
	}
	wait := sync.OnceValue(cmd.Wait)
	defer func() { cancel(); _ = input.Close(); _ = wait() }()
	if started != nil {
		started(cmd)
	}
	err = wait()
	if err != nil {
		return fmt.Errorf("owner helper setup failed: %w: %s", errors.Join(err, ctx.Err()), string(output.data))
	}
	return nil
}
func OwnerFixtureMain(run func() int, openAdmission func(string) *admissionstore.Store) int {
	if ownerLegacyChild(os.Args, os.Getenv) {
		return run()
	}
	if raw := os.Getenv(OwnerBuildEnv); raw != "" {
		return ownerBuildChild(raw)
	}
	root, err := OwnerRepoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		fmt.Fprintln(os.Stderr, "owner helper build information unavailable")
		return 1
	}
	flags, err := ownerHelperFlags(info.Settings)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ownerSetupTrace("environment")
	return runtimeenv.Run(func() int {
		scratch, err := os.MkdirTemp("", "m0-owner-build-*")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		cfg := OwnerBuildSpec{Root: root, Output: filepath.Join(scratch, "owner.test"), Flags: flags, Overlay: os.Getenv("GO_WEFT_TEST_M0_OWNER_OVERLAY")}
		if err = OwnerRunBuild(context.Background(), cfg, 4*time.Minute, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err = os.Setenv("GO_WEFT_TEST_M0_OWNER_BINARY", cfg.Output); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		openFixtureAdmission = openAdmission
		return run()
	})
}
