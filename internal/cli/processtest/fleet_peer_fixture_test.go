package processtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/fleetssh"
)

// fleetPeerProfile is the worker-host profile the fixture peer presents. The
// production ssh-peer reads the same facts from its installed profile.
type fleetPeerProfile struct {
	EnrollmentID string   `json:"enrollment_id"`
	Contract     string   `json:"contract"`
	Build        string   `json:"build"`
	Profile      string   `json:"profile"`
	NativeScope  string   `json:"native_scope"`
	WorkerID     string   `json:"worker_id"`
	Engines      []string `json:"engines"`
	Capacity     int      `json:"capacity"`
}

const fleetPeerProfileFile = "peer-profile.json"

// runFleetPeerFixture serves one readiness channel as the forced command of
// the fixture sshd. Only fleet frames go to stdout.
func runFleetPeerFixture(dir string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// #nosec G304 G703 -- test-owned path under the fixture temp directory.
	raw, err := os.ReadFile(filepath.Join(dir, fleetPeerProfileFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var p fleetPeerProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	reg := fleetssh.Registration{
		EnrollmentID: p.EnrollmentID, Build: p.Build, Profile: p.Profile, NativeOrigin: p.NativeScope,
		Worker: daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{
			WorkerID: p.WorkerID, Engines: p.Engines, MaxParallel: p.Capacity,
		}},
	}
	probe := func(context.Context) (public.ProcessHostIdentity, error) {
		return public.ProcessHostIdentity{ScopeID: p.NativeScope, BootID: fmt.Sprintf("%064x", 7)}, nil
	}
	err = fleetssh.RunReadinessPeer(ctx, os.Stdin, os.Stdout, p.Contract, reg, probe, func(fleetssh.PeerSession) error { return nil })
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
