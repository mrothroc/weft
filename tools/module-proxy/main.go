// Command module-proxy writes one exact Go module version to a file proxy.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/internal/moduleproxy"
)

func main() {
	repo := flag.String("repo", ".", "Git worktree")
	revision := flag.String("revision", "HEAD", "Git commit or tree")
	subdir := flag.String("subdir", "", "module directory relative to the worktree")
	version := flag.String("version", "", "module version")
	out := flag.String("out", "", "proxy directory")
	date := flag.String("time", "1970-01-01T00:00:00Z", "version timestamp in RFC3339")
	prefetch := flag.Bool("prefetch", false, "download and cache the checked first-release artifacts")
	refresh := flag.Bool("refresh-sums", false, "refresh go.sum for the staged nested trees")
	check := flag.Bool("check-sums", false, "check go.sum against the staged nested trees")
	flag.Parse()
	modes := 0
	for _, active := range []bool{*prefetch, *refresh, *check, *out != ""} {
		if active {
			modes++
		}
	}
	if modes != 1 || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	repoPath, err := filepath.Abs(*repo)
	if err == nil && *prefetch {
		err = moduleproxy.Prefetch(repoPath)
	} else if err == nil && *refresh {
		err = moduleproxy.RefreshSums(repoPath)
	} else if err == nil && *check {
		err = moduleproxy.CheckSums(repoPath)
	} else if err == nil {
		var timestamp time.Time
		timestamp, err = time.Parse(time.RFC3339, *date)
		if err == nil {
			err = moduleproxy.Pack(repoPath, *revision, *subdir, *version, *out, timestamp)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "module-proxy:", err)
		if errors.Is(err, moduleproxy.ErrCheckout) {
			os.Exit(1)
		}
		os.Exit(2)
	}
}
