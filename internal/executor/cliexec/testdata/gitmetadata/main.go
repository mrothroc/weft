// Git metadata fixture; deliberately built without race instrumentation.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var fixtureVersionOverride string // Populated by the helper build mutation test.

func main() { os.Exit(run()) }

func run() (code int) {
	defer func() {
		if failure := recover(); failure != nil {
			fmt.Fprintln(os.Stderr, failure)
			code = 97
		}
	}()
	if len(os.Args) == 2 && os.Args[1] == "--fixture-warmup" {
		return 0
	}
	if len(os.Args) == 2 && os.Args[1] == "--fixture-info" {
		fmt.Printf("%s\n%s\n", runtime.Version(), os.Getenv("GORACE"))
		return 0
	}
	if len(os.Args) < 6 || os.Args[4] != "--" {
		return 97
	}
	deniedPushURL := os.Args[1]
	launchGitOutputLimit, err := strconv.Atoi(os.Args[2])
	if err != nil || launchGitOutputLimit <= 0 {
		return 97
	}

	control := func(name string) string {
		data, err := os.ReadFile(filepath.Join(os.Args[3], name))
		if err != nil && !os.IsNotExist(err) {
			panic(err)
		}
		return string(data)
	}
	mode := control("MODE")
	if mode == "" {
		return 97
	}
	args := os.Args[5:]
	realGit := control("REAL")
	delegate := func(argv []string, env []string) int {
		cmd := exec.Command(realGit, argv...) // #nosec G702 -- realGit is the git path the test itself passes to this fixture helper; arguments are fixed fixture values.
		cmd.Env = env
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				return exit.ExitCode()
			}
			return 97
		}
		return 0
	}
	record := func(event string) {
		file, err := os.OpenFile(".git/git-fixture.trace", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			panic(err)
		}
		_, writeErr := fmt.Fprintln(file, event)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			panic("fixture trace write failed")
		}
	}
	if len(args) == 1 && args[0] == "--version" {
		record("version")
		switch control("VERSION_MODE") {
		case "error":
			fmt.Fprint(os.Stderr, "private-metadata file:///secret")
			return 1
		case "stderr":
			fmt.Fprint(os.Stderr, "private-metadata file:///secret")
		case "blocked":
			time.Sleep(30 * time.Second)
		}
		version := control("VERSION")
		if fixtureVersionOverride != "" {
			version = fixtureVersionOverride
		}
		fmt.Print(version)
		return 0
	}
	if len(args) == 3 && args[0] == "config" && args[2] == "weft.launchProbe" {
		record("probe")
		if mode == "probe-mismatch" {
			fmt.Println("wrong-nonce")
			return 0
		}
		if mode == "probe-ignored" {
			env := []string{}
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "GIT_CONFIG_COUNT=") {
					env = append(env, entry)
				}
			}
			return delegate(args, env)
		}
		return delegate(args, os.Environ())
	}
	if len(args) == 2 && args[0] == "rev-parse" {
		record("discover")
	}
	if len(args) == 1 && args[0] == "remote" {
		record("remotes")
		if stall, err := time.ParseDuration(control("STALL_REMOTES")); err == nil {
			// A transiently stalled exec, as on a loaded host: slow, then normal.
			time.Sleep(stall)
		}
		if mode == "invalid-remote" {
			fmt.Print("bad\rname\n")
			return 0
		}
	}
	if len(args) == 5 && strings.Join(args[:4], " ") == "remote get-url --push --all" {
		name := args[4]
		reset := false
		count, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
		for i := 0; i < count; i++ {
			if os.Getenv("GIT_CONFIG_KEY_"+strconv.Itoa(i)) == "remote."+name+".pushurl" && os.Getenv("GIT_CONFIG_VALUE_"+strconv.Itoa(i)) == "" {
				reset = true
			}
		}
		phase := "A"
		if reset {
			phase = "B"
		}
		record(phase + ":" + name)
		if fifo := control("BLOCK_PUSH"); fifo != "" {
			fmt.Fprint(os.Stderr, "private-metadata file:///secret")
			file, err := os.Open(fifo) // The test holds the write end closed until cancellation.
			if err != nil {
				return 97
			}
			_ = file.Close()
		}
		switch mode {
		case "error":
			fmt.Fprint(os.Stderr, "private-metadata file:///secret")
			return 1
		case "partial-error":
			if name == "zeta" {
				return 1
			}
			fmt.Print(deniedPushURL + "\n")
			return 0
		case "stderr-truncated":
			fmt.Fprint(os.Stderr, strings.Repeat("x", launchGitOutputLimit+1))
			return 0
		case "truncated":
			fmt.Print(strings.Repeat("x", launchGitOutputLimit+1))
			return 0
		case "live-only":
			fmt.Print("file:///secret\n")
			return 0
		case "mixed":
			if name == "alpha" && reset || name == "zeta" && !reset {
				fmt.Print(deniedPushURL + "\n")
			} else {
				fmt.Print("file:///secret\n" + deniedPushURL + "\n")
			}
			return 0
		}
		cmd := exec.Command(realGit, "config", "--get-all", "remote."+name+".pushurl") // #nosec G702 -- realGit is the git path the test itself passes to this fixture helper; arguments are fixed fixture values.
		data, err := cmd.Output()
		if err != nil {
			panic("fixture pushurl query failed")
		}
		values := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if mode == "modern" || mode == "rewritten" || (mode == "late-legacy" && name != control("LEGACY_REMOTE")) {
			var effective []string
			for _, value := range values {
				if value == "" {
					effective = nil
				} else {
					effective = append(effective, value)
				}
			}
			values = effective
		}
		for _, value := range values {
			if mode == "rewritten" && value == deniedPushURL {
				value = "file:///secret"
			}
			fmt.Println(value)
		}
		return 0
	}
	return delegate(args, os.Environ())
}
