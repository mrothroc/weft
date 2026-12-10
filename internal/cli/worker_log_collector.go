package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/pflag"
	"wefthq.dev/weft/internal/worker/logsink"
)

const flagHeadlessLogCollector = "headless-log-collector"

// Collector boot precedes all application/plugin initialization. It consumes only private descriptors.
func workerCollectorInvocation(resolved commandResolution, argv []string) (bool, error) {
	// The collector's private re-exec frame starts with the two command
	// words. Cobra establishes their identity before we verify their position.
	if resolved.err != nil || resolved.cmd != workerStartCmd || len(argv) < 2 || !slices.Equal(argv[2:], resolved.remaining) {
		return false, nil
	}
	probe := startupFlags(resolved.cmd, "collector-startup", nil)
	probe.ParseErrorsAllowlist.UnknownFlags = true
	_ = probe.Parse(resolved.remaining)
	if !probe.Changed(flagHeadlessLogCollector) {
		return false, nil
	}
	flags := pflag.NewFlagSet("collector", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	enabled := flags.Bool(flagHeadlessLogCollector, false, "")
	path := flags.String(flagHeadlessLogPath, "", "")
	if err := flags.Parse(resolved.remaining); err != nil {
		return true, fmt.Errorf("invalid collector boot arguments")
	}
	if !*enabled || flags.NArg() != 0 || !filepath.IsAbs(*path) {
		return true, fmt.Errorf("invalid collector boot arguments")
	}
	return true, runWorkerLogCollector(*path, logsink.Options{})
}

func collectorEnvironment() []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "WEFT_HOST_LIFETIME_FD"+"=") {
			env = append(env, v)
		}
	}
	return append(env, "WEFT_HOST_LIFETIME_FD"+"=4")
}
