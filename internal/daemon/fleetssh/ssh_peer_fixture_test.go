package fleetssh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// The forced command re-execs this test binary. Only fleet transport goes on stdout.
func runSSHPeerFixture(dir string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// #nosec G703 -- test-owned path under the fixture temp directory.
	if scenario, err := os.ReadFile(filepath.Join(dir, "readiness-scenario")); err == nil {
		return runSSHReadinessFixture(ctx, dir, string(scenario))
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	enrollment := fixtureEnrollment()
	err := RunPeer(ctx, os.Stdin, os.Stdout, enrollment.Contract, fixtureRegistration(enrollment), PeerOptions{Prune: func(context.Context) error { return nil }}, func(peer PeerSession) error {
		if peer.Instance() != "authority-session-1" {
			return fmt.Errorf("peer did not receive the coordinator-issued session instance")
		}
		// #nosec G703 -- test-owned path under the fixture temp directory.
		if err := os.WriteFile(filepath.Join(dir, "peer.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return err
		}
		// #nosec G703 -- test-owned path under the fixture temp directory.
		if _, err := os.Stat(filepath.Join(dir, "peer-worker-operations")); err == nil {
			if err := runFixtureWorkerOperations(ctx, peer); err != nil {
				// #nosec G703 -- test-owned path under the fixture temp directory.
				if writeErr := os.WriteFile(filepath.Join(dir, "peer-worker-error"), []byte(err.Error()), 0o600); writeErr != nil {
					return writeErr
				}
				return err
			}
		} else {
			reply, err := fixtureCall(ctx, peer)
			if err != nil {
				return err
			}
			if !reply.Ready {
				return fmt.Errorf("fixture request did not return ready")
			}
		}
		// #nosec G703 -- test-owned path under the fixture temp directory.
		return os.WriteFile(filepath.Join(dir, "peer-received-reply"), nil, 0o600)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func runSSHReadinessFixture(ctx context.Context, dir, scenario string) int {
	// #nosec G703 -- test-owned path under the fixture temp directory.
	in, err := os.OpenFile(filepath.Join(dir, "readiness-in"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = in.Close() }()
	// #nosec G703 -- test-owned path under the fixture temp directory.
	out, err := os.OpenFile(filepath.Join(dir, "readiness-out"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = out.Close() }()
	e := readinessEnrollment()
	reg := fixtureRegistration(e)
	if scenario == "changed-scope" {
		reg.NativeOrigin = changedScope
	}
	if scenario == "identity-failure" {
		fmt.Fprintln(os.Stderr, redactionCanary)
	}
	err = RunReadinessPeer(ctx, io.TeeReader(os.Stdin, in), io.MultiWriter(out, os.Stdout), e.Contract, reg,
		readinessFixtureProbe(scenario), func(p PeerSession) error {
			if scenario != "lease" {
				return errors.New("refused readiness peer reached its ready callback")
			}
			return requestReadinessLease(ctx, p)
		})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func readinessFixtureProbe(scenario string) func(context.Context) (public.ProcessHostIdentity, error) {
	return func(context.Context) (public.ProcessHostIdentity, error) {
		scope := fixtureScope
		switch scenario {
		case "changed-scope":
			scope = changedScope
		case "identity-failure":
			diag := fixtureMachineDiagnostic()
			return public.ProcessHostIdentity{}, errors.Join(&diag, errors.New(redactionCanary))
		}
		return public.ProcessHostIdentity{ScopeID: scope, BootID: fixtureBoot}, nil
	}
}
