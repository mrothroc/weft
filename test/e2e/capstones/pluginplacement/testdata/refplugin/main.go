//go:build unix

// Command refplugin is the capstone's reference plugin. It is a fixture: it
// serves weft-local's public stdio surface unchanged and adds a "placement"
// component that provides placement:ref-edge. The provider runs each accepted
// job in-process through core/worker's RunOnce, with fixture-only authority, a
// fixture reporter and the real codex adapter against a fake engine on PATH.
// Upload returns once the source is recorded; the run itself happens in a
// detached job process started from this binary. It is never shipped, and the stock bundled weft-local is not affected by it.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	hostplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/hostlifetime"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == jobMode {
		if err := runJob(os.Args[2]); err != nil {
			fmt.Fprintf(os.Stderr, "refplugin job: %v\n", err)
			os.Exit(1)
		}
		return
	}
	// Everything in-process (engine adapters, git, logging) must stay off the
	// protocol stream, so the protocol keeps a private copy of stdout and the
	// process's fd 1 becomes stderr.
	protocol, err := privateStdout()
	if err != nil {
		fmt.Fprintf(os.Stderr, "refplugin: %v\n", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := hostlifetime.Run(ctx, func(ctx context.Context) error { return run(ctx, protocol) }, hostlifetime.DefaultGrace); err != nil {
		fmt.Fprintf(os.Stderr, "refplugin: %v\n", err)
		os.Exit(1)
	}
}

func privateStdout() (*os.File, error) {
	fd, err := unix.FcntlInt(1, unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, err
	}
	if err := unix.Dup2(2, 1); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "plugin-protocol"), nil
}

func run(ctx context.Context, protocol *os.File) error {
	root := os.Getenv("WEFT_PROJECT_ROOT")
	if root == "" {
		return errors.New("WEFT_PROJECT_ROOT is required")
	}
	dbPath := os.Getenv("WEFT_DB")
	if dbPath == "" {
		dbPath = filepath.Join(root, ".weft", "sdlc.db")
	}
	options := []weftlocal.Option{weftlocal.WithProjectRoot(root), weftlocal.WithRuntimeInputs(runtimepath.CaptureProcess().Paths)}
	policy, err := hostplugin.DecodeSelectedStoreReadPolicy(os.Getenv(hostplugin.StoreAbsentReadsEnvKey))
	switch {
	case err != nil:
		options = append(options, weftlocal.WithStoreReadRefusal(err.Error()))
	case policy.RefusalMessage != "":
		options = append(options, weftlocal.WithStoreReadRefusal(policy.RefusalMessage))
	}
	plugin, err := weftlocal.New(dbPath, options...)
	if err != nil {
		return fmt.Errorf("init weft-local: %w", err)
	}
	defer func() { _ = plugin.Close() }()

	registry := pluginserver.NewRegistry()
	components, err := pluginserver.RegisterStdioHandlers(registry, plugin, nil)
	if err != nil {
		return err
	}
	provider, err := newProvider()
	if err != nil {
		return err
	}
	provider.register(registry)
	components = append(components, placementComponent)
	return pluginserver.NewServer("weft-local", "refplugin", components, registry).Serve(ctx, os.Stdin, protocol)
}
