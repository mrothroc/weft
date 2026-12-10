package poolstore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/fleetssh"
)

// watchPeerProfile is what the fixture peer presents when it registers.
type watchPeerProfile struct {
	Registration fleetssh.Registration `json:"registration"`
	Contract     string                `json:"contract"`
}

const watchPeerProfileFile = "peer-profile.json"

func writeWatchPeerProfile(dir string, e fleetssh.Enrollment) error {
	raw, err := json.Marshal(watchPeerProfile{Contract: e.Contract, Registration: fleetssh.Registration{
		EnrollmentID: e.ID, Build: e.Build, Profile: e.Profile, NativeOrigin: e.NativeOrigin,
		Worker: daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{
			WorkerID: e.Worker.Identity.WorkerID, Engines: e.Worker.Identity.Engines, MaxParallel: e.Worker.Identity.MaxParallel,
		}},
	}})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, watchPeerProfileFile), raw, 0o600)
}

// runWatchPeer registers once and then holds the channel open until the
// coordinator closes it, as an idle polling worker would.
func runWatchPeer(dir string) int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// #nosec G304 G703 -- test-owned path under the fixture temp directory.
	raw, err := os.ReadFile(filepath.Join(dir, watchPeerProfileFile))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var p watchPeerProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// The coordinator ending the channel is this peer's normal exit.
	_ = fleetssh.RunPeer(ctx, os.Stdin, os.Stdout, p.Contract, p.Registration, fleetssh.PeerOptions{Prune: func(context.Context) error { return nil }}, func(session fleetssh.PeerSession) error {
		if held, ok := session.(interface{ Context() context.Context }); ok {
			<-held.Context().Done()
			return nil
		}
		return fmt.Errorf("peer session exposes no channel context")
	})
	return 0
}
