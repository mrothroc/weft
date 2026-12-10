package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func gitTestArgs() []string {
	for i, a := range os.Args {
		if a == "--" {
			return os.Args[i+1:]
		}
	}
	return nil
}

func TestGitHangChild(t *testing.T) {
	args := gitTestArgs()
	if len(args) < 2 || args[0] != "git-hang" {
		return
	}
	if err := os.WriteFile(args[1], []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		panic(err)
	}
	for {
		time.Sleep(time.Hour)
	}
}

func gitHangShim(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pid := filepath.Join(dir, "pid")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The shim and executable are test-owned; quote paths for the shell.
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := "#!/bin/sh\nexec " + quote(binary) + " -test.run=^TestGitHangChild$ -- git-hang " + quote(pid) + "\n"
	prepareGitShim(t, filepath.Join(dir, "git"), script)
	t.Cleanup(func() {
		b, err := os.ReadFile(pid)
		if err == nil {
			id, err := strconv.Atoi(string(b))
			if err == nil {
				proc, err := os.FindProcess(id)
				if err == nil {
					_ = proc.Kill()
				}
			}
		}
	})
	return dir
}

func TestGitLookupHost(t *testing.T) {
	args := gitTestArgs()
	if len(args) < 2 || args[0] != "git-host" {
		return
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	_, ok := gitCommonDirResolved(args[1])
	if ok {
		fmt.Fprintln(os.Stderr, "timed-out Git output was trusted")
		os.Exit(2)
	}
	fmt.Fprintln(os.Stderr, "LOOKUP_RETURNED_FALSE")
	os.Exit(0)
}

func TestGitCommonDirLookupTimeout(t *testing.T) {
	shim := gitHangShim(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	root := t.TempDir()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestGitLookupHost$", "--", "git-host", root)
	cmd.Env = append(os.Environ(), "PATH="+shim)
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stderr = &out
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("Git init exceeded lookup bound: %s", out.String())
	}
	if err != nil {
		t.Fatalf("Git lookup: %v: %s", err, out.String())
	}
	if !strings.Contains(out.String(), "level=WARN") || !strings.Contains(out.String(), "git common-directory lookup timed out") {
		t.Fatalf("Git timeout WARN missing: %s", out.String())
	}
	if !strings.Contains(out.String(), "root="+root) {
		t.Fatalf("Git timeout WARN missing root: %s", out.String())
	}
	var elapsed float64
	for _, field := range strings.Fields(out.String()) {
		if value, ok := strings.CutPrefix(field, "elapsed_ms="); ok {
			elapsed, err = strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("Git timeout WARN invalid elapsed: %v", err)
			}
		}
	}
	if elapsed <= 0 {
		t.Fatalf("Git timeout WARN missing elapsed: %s", out.String())
	}
	t.Log(out.String())
}

func TestGitScriptChild(t *testing.T) {
	args := gitTestArgs()
	if len(args) < 6 || args[0] != "git-script" {
		return
	}
	scenario, fixture, dir := args[1], args[2], args[4]
	f, err := os.OpenFile(filepath.Join(fixture, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	_, err = fmt.Fprintln(f, dir)
	if err != nil {
		panic(err)
	}
	if err = f.Close(); err != nil {
		panic(err)
	}
	if scenario == "batch" && strings.HasSuffix(dir, "first") {
		if _, err := fmt.Fprintln(os.Stdout, ".git"); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	if scenario == "batch" {
		time.Sleep(2 * time.Second)
		if _, err := fmt.Fprintln(os.Stdout, ".git"); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	if scenario == "partial" {
		if _, err := fmt.Fprintln(os.Stdout, filepath.Join(dir, ".git")); err != nil {
			panic(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fixture, "pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		panic(err)
	}
	for {
		time.Sleep(time.Hour)
	}
}

func gitScenarioShim(t *testing.T, scenario string) string {
	t.Helper()
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := "#!/bin/sh\nexec " + q(binary) + " -test.run=^TestGitScriptChild$ -- git-script " + q(scenario) + " " + q(dir) + " \"$@\"\n"
	prepareGitShim(t, filepath.Join(dir, "git"), script)
	t.Cleanup(func() {
		b, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err == nil {
			id, err := strconv.Atoi(string(b))
			if err == nil {
				proc, err := os.FindProcess(id)
				if err == nil {
					_ = proc.Kill()
				}
			}
		}
	})
	return dir
}

type gitStateFixture struct {
	Mode     string
	Roots    []string
	External string
	Shim     string
}

func TestGitStateHost(t *testing.T) {
	args := gitTestArgs()
	if len(args) < 2 || args[0] != "git-state" {
		return
	}
	var fixture gitStateFixture
	if err := json.Unmarshal([]byte(args[1]), &fixture); err != nil {
		panic(err)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if fixture.Mode == "partial" {
		_, ok := gitCommonDirResolved(fixture.Roots[0])
		if ok {
			t.Fatal("timed-out Git output was trusted")
		}
		return
	}
	p, err := New(filepath.Join(fixture.Roots[0], "unused.db"), WithProjectRoot(fixture.Roots[0]), WithReviewRoots(fixture.Roots[1:]))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if fixture.Mode == "batch" {
		data, err := os.ReadFile(filepath.Join(fixture.Shim, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		if len(strings.Fields(string(data))) > 3 {
			t.Fatal("Git probe started after batch deadline")
		}
		first, err := filepath.EvalSymlinks(filepath.Join(fixture.Roots[0], ".git"))
		if err != nil {
			t.Fatal(err)
		}
		retained := false
		for _, identity := range p.allowlistGitCommonDirs {
			if identity == first {
				retained = true
			}
		}
		if !retained {
			t.Fatalf("verified Git identities lost: %v", p.allowlistGitCommonDirs)
		}
		return
	}
	for _, root := range fixture.Roots {
		if _, ok := p.reviewRootResolvedIfAllowed(root); !ok {
			t.Fatal("configured root lost after Git timeout")
		}
		if _, err := p.DaemonCapabilities().ResolveGateRoot(root); err != nil {
			t.Fatal("configured gate root lost after Git timeout")
		}
	}
	if _, ok := p.reviewRootResolvedIfAllowed(fixture.External); ok {
		t.Fatal("external root accepted without verified common directory")
	}
	if _, err := p.DaemonCapabilities().ResolveGateRoot(fixture.External); err == nil {
		t.Fatal("external gate root accepted without verified common directory")
	}
	params, err := json.Marshal(map[string]string{"action": "review", "root": fixture.External, "code_files": filepath.Join(fixture.External, "seed")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleRequest(context.Background(), "code", params); err == nil {
		t.Fatal("external code root accepted without verified common directory")
	}
}

func runGitStateFixture(t *testing.T, fixture gitStateFixture) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestGitStateHost$", "--", "git-state", string(b))
	cmd.Env = append(os.Environ(), "PATH="+fixture.Shim)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("Git init exceeded lookup bound: %s", out)
	}
	if err != nil {
		t.Fatalf("Git state guard: %v\n%s", err, out)
	}
}

func TestGitCommonDirStartupBatchBudget(t *testing.T) {
	base := t.TempDir()
	roots := []string{}
	for _, name := range []string{"first", "second", "third", "fourth"} {
		root := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, root)
	}
	runGitStateFixture(t, gitStateFixture{Mode: "batch", Roots: roots, Shim: gitScenarioShim(t, "batch")})
}
func TestGitCommonDirPartialOutputRefused(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	runGitStateFixture(t, gitStateFixture{Mode: "partial", Roots: []string{root}, Shim: gitScenarioShim(t, "partial")})
}
func TestGitCommonDirTimeoutPreservesAuthorization(t *testing.T) {
	root := t.TempDir()
	external := filepath.Join(t.TempDir(), "worktree")
	run := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture Git: %v %s", err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(root, "seed"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "seed")
	run("commit", "-qm", "seed")
	run("worktree", "add", "--detach", external)
	review := t.TempDir()
	runGitStateFixture(t, gitStateFixture{Mode: "authorization", Roots: []string{root, review}, External: external, Shim: gitScenarioShim(t, "hang")})
}

func TestGitPipeChild(t *testing.T) {
	args := gitTestArgs()
	if len(args) < 2 || args[0] != "git-pipe" {
		return
	}
	if err := os.WriteFile(args[1], []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		panic(err)
	}
	for {
		time.Sleep(time.Hour)
	}
}
func TestGitPipeHost(t *testing.T) {
	args := gitTestArgs()
	if len(args) < 2 || args[0] != "pipe-host" {
		return
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	_, ok := gitCommonDirResolved(args[1])
	if ok {
		t.Fatal("incomplete pipe result was trusted")
	}
}
func TestGitCommonDirInheritedPipeWait(t *testing.T) {
	dir := t.TempDir()
	pid := filepath.Join(dir, "pid")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := "#!/bin/sh\n" + q(binary) + " -test.run=^TestGitPipeChild$ -- git-pipe " + q(pid) + " &\nexit 0\n"
	prepareGitShim(t, filepath.Join(dir, "git"), script)
	t.Cleanup(func() {
		b, err := os.ReadFile(pid)
		if err == nil {
			id, err := strconv.Atoi(string(b))
			if err == nil {
				p, err := os.FindProcess(id)
				if err == nil {
					_ = p.Kill()
				}
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestGitPipeHost$", "--", "pipe-host", t.TempDir())
	cmd.Env = append(os.Environ(), "PATH="+dir)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("Git pipe wait exceeded bound: %s", out)
	}
	if err != nil {
		t.Fatalf("pipe lookup: %v %s", err, out)
	}
	if !strings.Contains(string(out), "reason=pipe_wait_expired") {
		t.Fatalf("Git pipe timeout WARN missing: %s", out)
	}
}

func TestGitCommonDirResults(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		allowed    bool
	}{{"relative", "printf '.git\\n'", true}, {"empty", "exit 0", false}, {"non_repository", "exit 1", false}, {"unresolvable", "printf 'missing\\n'", false}, {"missing_binary", "", false}} {
		t.Run(tc.name, func(t *testing.T) {
			shim := t.TempDir()
			if tc.body != "" {
				prepareGitShim(t, filepath.Join(shim, "git"), "#!/bin/sh\n"+tc.body+"\n")
			}
			t.Setenv("PATH", shim)
			got, ok := gitCommonDirResolved(root)
			if ok != tc.allowed {
				t.Fatalf("Git result admission mismatch: %q %v", got, ok)
			}
			if ok {
				want, err := filepath.EvalSymlinks(filepath.Join(root, ".git"))
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("Git common-directory normalization mismatch: %q want %q", got, want)
				}
			}
		})
	}
}

// prepareGitShim pays first-exec assessment before the production command clock.
// Its test-only guard proves the script ran without starting the hanging body.
func prepareGitShim(t *testing.T, path, body string) {
	t.Helper()
	marker := path + ".prepared"
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	guard := "[ \"${WEFT_HS_PREPARE:-}\" = 1 ] && { : > " + q(marker) + "; exit 0; }\n"
	body = "#!/bin/sh\n" + guard + strings.TrimPrefix(body, "#!/bin/sh\n")
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	cmd.Env = append(os.Environ(), "WEFT_HS_PREPARE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Git shim preparation failed: %v %s", err, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("Git shim preparation not reached: %v", err)
	}
}
