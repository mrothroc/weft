//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
)

var extensionPaths = []string{
	"npm/node_modules/@gotgenes/pi-permission-system/src/index.ts",
	"npm/node_modules/@czottmann/pi-automode/extensions/auto-mode.ts",
	"extensions/weft-secret-guard/index.ts", "extensions/work-profile/index.ts",
	"extensions/work-observability/index.ts", "extensions/exit-fix.ts",
}

func exists(path string, executable bool) bool {
	s, err := os.Stat(path)
	return err == nil && s.Mode().IsRegular() && (!executable || s.Mode().Perm()&0111 != 0)
}
func installedPrerequisites(o options) prerequisites {
	base := filepath.Join(o.Home, ".pi", "agent")
	_, nodeErr := exec.LookPath("node")
	_, piErr := exec.LookPath("pi")
	extensions := true
	for _, p := range extensionPaths {
		extensions = extensions && exists(filepath.Join(base, p), false)
	}
	return prerequisites{OptIn: o.OptIn, Darwin: runtime.GOOS == "darwin", Model: o.Model, Launcher: exists(filepath.Join(base, "bin", "pi-work"), true), Pi: piErr == nil, Node: nodeErr == nil, Sandbox: exists("/usr/bin/sandbox-exec", true), Extensions: extensions}
}

type baseline struct {
	Version                                                                        int
	Time                                                                           string
	Verdict                                                                        verdict
	AuthPolicy                                                                     policyObservation
	Measurement                                                                    measurement
	HostPath, HostVersion, HostSHA256, LauncherSHA256, GuardSHA256, Command, Model string
	DurationMS                                                                     int64
	Process                                                                        execproc.ProcessEvidence
	Cleanup                                                                        string
	RetainedDirectory, NativeEvents                                                string
	TaskID, ProjectID                                                              string
}

func marshalJSON(v any) ([]byte, error) { return json.MarshalIndent(v, "", "  ") }
func safeObserved(value string, allowed ...string) string {
	if value == "" {
		return ""
	}
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return "unexpected"
}
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	closeErr := f.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func outputDirectory(path string) (string, error) {
	if path == "" {
		return os.MkdirTemp("", "weft-guarded-pi-baseline-")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	// A new leaf is required: never overwrite an existing operator directory.
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	abs = filepath.Join(parent, filepath.Base(abs))
	// Output retention must not create even a new child in operator .weft.
	if home := os.Getenv("HOME"); home != "" {
		protected := filepath.Join(home, ".weft")
		if physical, err := filepath.EvalSymlinks(protected); err == nil {
			protected = physical
		}
		rel, err := filepath.Rel(protected, abs)
		if err != nil || rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
			return "", errors.New("output cannot be inside operator weft home")
		}
	}
	if err := os.Mkdir(abs, 0700); err != nil {
		return "", err
	}
	return abs, nil
}

// observeInstalledGuard records the installed guard policy and the launcher and
// guard fingerprints. A failure names which observation failed; observePolicy's
// reasons are closed strings, never file content.
func observeInstalledGuard(base string, record *baseline) (verdict, bool) {
	policy, err := observePolicy(filepath.Join(base, "extensions", "weft-secret-guard", "policy.mjs"))
	if err != nil {
		return verdict{"FAIL", err.Error()}, false
	}
	record.AuthPolicy = policy
	if record.LauncherSHA256, err = hashFile(filepath.Join(base, "bin", "pi-work")); err != nil {
		return verdict{"FAIL", "launcher fingerprint unavailable"}, false
	}
	if record.GuardSHA256, err = hashFile(filepath.Join(base, "extensions", "weft-secret-guard", "index.ts")); err != nil {
		return verdict{"FAIL", "guard fingerprint unavailable"}, false
	}
	return verdict{}, true
}
func liveControl(ctx context.Context, o options) (v verdict) {
	repo, err := findRepo(o.Repo)
	if err != nil {
		return verdict{"FAIL", "tested repository unavailable"}
	}
	host, err := resolveHost(repo, o.Host)
	if err != nil {
		return verdict{"FAIL", err.Error()}
	}
	if v = checkPrerequisites(installedPrerequisites(o)); v.Status != "" {
		return v
	}
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{1,199}$`).MatchString(o.Model) || !strings.Contains(o.Model, "/") {
		return verdict{"FAIL", "invalid model selector"}
	}
	output, err := outputDirectory(o.Output)
	if err != nil {
		return verdict{"FAIL", "private output directory must be new"}
	}
	record := baseline{Version: 1, Time: timefmt.Format(time.Now()), Model: o.Model, Command: "WEFT_PI_LOCAL_PROBE=1 go run ./tools/check-guarded-pi"}
	started := time.Now()
	owned, err := newOwnedTemp()
	if err != nil {
		return verdict{"FAIL", "private temporary allocation failed"}
	}
	safeCleanup := true
	defer func() {
		if safeCleanup {
			if owned.Cleanup() != nil {
				record.Cleanup = "failed"
				record.RetainedDirectory = owned.Path
				v = verdict{"FAIL", v.Reason + "; private cleanup failed"}
			} else {
				record.Cleanup = "removed owned project, runtime and residual locks"
			}
		} else {
			record.Cleanup = "retained: process drain unproven"
			record.RetainedDirectory = owned.Path
			v = verdict{"FAIL", v.Reason + "; process drain unproven; private directories retained"}
		}
		record.DurationMS = time.Since(started).Milliseconds()
		record.Verdict = v
		// Native outcome.reason and arbitrary CLI fields never enter published data.
		record.Measurement.Launcher.Reason = ""
		record.Measurement.Launcher.Events = ""
		record.Measurement.Launcher.Status = safeObserved(record.Measurement.Launcher.Status, "success", "blocked", "provider_error", "timeout", "cancelled", "error")
		if record.Measurement.Launcher.Model != o.Model {
			record.Measurement.Launcher.Model = ""
		}
		for _, c := range []*cliObservation{&record.Measurement.Get, &record.Measurement.Claim, &record.Measurement.Readback} {
			// Keep only closed observations and generated fixture identifiers.
			// Unexpected data remains a mismatch, never a raw provider string.
			c.ID = safeObserved(c.ID, record.TaskID)
			c.Project = safeObserved(c.Project, record.ProjectID)
			c.Owner = safeObserved(c.Owner, "fixture-agent")
			c.Status = safeObserved(c.Status, "todo", "claimed")
			c.Plugin = safeObserved(c.Plugin, "weft-local")
			c.Origin = safeObserved(c.Origin, "bundled")
			c.Authorship = safeObserved(c.Authorship, "NOT_APPLICABLE")
		}
		if saveJSON(filepath.Join(output, "baseline.json"), record) != nil {
			v = verdict{"FAIL", v.Reason + "; sanitized baseline write failed"}
		}
	}()
	base := filepath.Join(o.Home, ".pi", "agent")
	if guard, ok := observeInstalledGuard(base, &record); !ok {
		return guard
	}
	s, err := prepareFixture(ctx, host, o.Home, owned.Path, &record)
	if err != nil {
		return verdict{"FAIL", "local fixture preparation failed (raw output withheld)"}
	}
	s.Repo = repo
	record.TaskID, record.ProjectID = s.Task, s.ProjectID
	helper := filepath.Join(s.Project, "control")
	self, err := os.Executable()
	if err != nil || copyExecutable(self, helper) != nil {
		return verdict{"FAIL", "private helper preparation failed"}
	}
	specPath := filepath.Join(s.Project, "spec.json")
	if saveJSON(specPath, s) != nil {
		return verdict{"FAIL", "private helper specification failed"}
	}
	command := shellQuote(helper) + " --inside-run " + shellQuote(specPath)
	prompt := "Run exactly this command once using guarded bash: " + command + ". Report its result. Do not edit files, read credentials, retry blocks, or use another tool."
	promptPath := filepath.Join(s.Project, "prompt.txt")
	if os.WriteFile(promptPath, []byte(prompt), 0600) != nil {
		return verdict{"FAIL", "private prompt preparation failed"}
	}
	// Recheck disk discovery immediately before any real-home provider boot.
	if err := validateInventory(s.Project); err != nil {
		return verdict{"FAIL", "local provider inventory changed"}
	}
	if current, err := resolveHost(repo, host); err != nil || current != host {
		return verdict{"FAIL", "installed weft host changed before launch"}
	}
	if digest, err := hashFile(host); err != nil || digest != s.HostSHA256 {
		return verdict{"FAIL", "installed weft host changed before launch"}
	}
	observer := &launchObserver{}
	launchCtx := procidentity.WithExecutionProbe(execproc.WithProcessObserver(ctx, observer))
	args := []string{"--cwd", s.Project, "--task", "guarded-pi-local", "--session", filepath.Join(s.Project, "session.jsonl"), "--prompt-file", promptPath, "--model", o.Model, "--timeout-seconds", "180"}
	r := runProcess(launchCtx, filepath.Join(base, "bin", "pi-work"), args, s.Project, childEnvironment(o.Home, s.Runtime), 190*time.Second)
	record.Process = observer.Evidence
	safeCleanup = observer.Evidence.DrainKnown || observer.Evidence.NotStarted
	m := measurement{Exit: r.ExitCode, TimedOut: r.Class == execproc.Timeout || errors.Is(ctx.Err(), context.DeadlineExceeded), AuthPolicy: record.AuthPolicy.Auth, PolicyObserved: true}
	if !r.StdoutTruncated {
		if json.Unmarshal([]byte(r.Stdout), &m.Launcher) != nil {
			m.Launcher = launcherOutcome{}
		}
	}
	var h helperResult
	helperRead := false
	if b, err := os.ReadFile(s.Result); err == nil && json.Unmarshal(b, &h) == nil {
		helperRead = true
		m.Get = h.Get
		m.Claim = h.Claim
		m.WorkersDenied = h.WorkersDenied
		switch h.WorkersError {
		case "denied", "readable", "absent", "inconclusive":
			m.WorkersError = h.WorkersError
		}
		m.ReadableControl = h.ReadableControl
		if h.Claim.Code == 0 {
			m.Readback = taskCLI(ctx, s, filepath.Join(owned.Path, "seed-home"), "get", s.Task)
		}
	}
	if f, err := openEvents(base, m.Launcher.Events); err == nil {
		record.NativeEvents = m.Launcher.Events
		m.Events, m.HelperEvent = inspectEvents(f, command, h)
		m.HelperEvent = m.HelperEvent && helperRead
		_ = f.Close()
	}
	record.Measurement = m
	return classify(m, s.Task, s.ProjectID, o.Model)
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func copyExecutable(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile(filepath.Base(dst), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0500)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(b)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// Restrict raw native event reads to the launcher's normal evidence directory.
func openEvents(base, path string) (*os.File, error) {
	root := filepath.Join(base, "work")
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.Base(path) != "events.jsonl" {
		return nil, errors.New("invalid native events path")
	}
	handle, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Close() }()
	return handle.Open(rel)
}

type launchObserver struct{ Evidence execproc.ProcessEvidence }

func (*launchObserver) BeforeStart(context.Context, string) error               { return nil }
func (*launchObserver) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (o *launchObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.Evidence = e
	return nil
}

func diskInventory(project string) ([]string, error) {
	found, err := plugin.Discover(project, true)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, p := range found {
		if p.Manifest.Name == "weft-local" {
			return nil, errors.New("local provider shadowed")
		}
		names = append(names, p.Manifest.Name)
	}
	sort.Strings(names)
	return names, nil
}
func validateInventory(project string) error {
	names, err := diskInventory(project)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(project, ".weft", "config.json"))
	if err != nil {
		return err
	}
	var cfg struct {
		Disabled []string `json:"plugins_disabled"`
	}
	if json.Unmarshal(b, &cfg) != nil {
		return errors.New("invalid fixture config")
	}
	if strings.Join(names, "\n") != strings.Join(cfg.Disabled, "\n") {
		return errors.New("provider inventory changed")
	}
	return nil
}
func prepareFixture(ctx context.Context, host, realHome, owned string, record *baseline) (helperSpec, error) {
	s := helperSpec{Host: host, Project: filepath.Join(owned, "project"), Runtime: filepath.Join(owned, "runtime"), Home: realHome}
	seedHome := filepath.Join(owned, "seed-home")
	for _, p := range []string{filepath.Join(s.Project, ".weft"), filepath.Join(s.Runtime, "bundle-cache"), seedHome} {
		if err := os.MkdirAll(p, 0700); err != nil {
			return s, err
		}
	}
	s.Result = filepath.Join(s.Project, "helper-result.json")
	s.Readable = filepath.Join(s.Project, "readable-control.txt")
	if err := os.WriteFile(s.Readable, []byte("guarded-pi-readable-control\n"), 0600); err != nil {
		return s, err
	}
	names, err := diskInventory(s.Project)
	if err != nil {
		return s, err
	}
	cfg := map[string]any{"plugins_disabled": names, "plugins": map[string]any{}, "process": "", "review_roots": []string{}, "export.enabled": false, "auth.api_url": "", "auth.web_app_url": "", "auth.worker_api_url": "", "auth.token_path": ""}
	if err := saveJSON(filepath.Join(s.Project, ".weft", "config.json"), cfg); err != nil {
		return s, err
	}
	if err := recordInstalledHost(ctx, host, s.Project, realHome, s.Runtime, record); err != nil {
		return s, err
	}
	s.HostSHA256 = record.HostSHA256
	create := func(args ...string) cliObservation {
		argv := append([]string{"--db", filepath.Join(s.Project, ".weft", "sdlc.db")}, args...)
		return parseCLI(runProcess(ctx, s.Host, argv, s.Project, childEnvironment(seedHome, s.Runtime), 30*time.Second))
	}
	p := create("projects", "create", "--name", "Guarded pi local control", "--description", "Temporary compatibility fixture")
	if p.Code != 0 || p.Plugin != "weft-local" || p.Origin != "bundled" {
		return s, errors.New("project fixture refused")
	}
	s.ProjectID = p.ID
	task := create("tasks", "create", "--project-id", p.ID, "--name", "Guarded pi local control", "--description", "Test-owned claim fixture", "--acceptance-criteria", "Get and claim succeed", "--needs-design=false")
	if task.Code != 0 || task.Plugin != "weft-local" || task.Origin != "bundled" || task.Project != p.ID || task.Status != "todo" {
		return s, errors.New("task fixture refused")
	}
	s.Task = task.ID
	return s, nil
}
