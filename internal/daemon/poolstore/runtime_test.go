package poolstore

import (
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/fleetssh/fleetsshtest"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	// The real-sshd fixture runs this test binary as its forced command.
	if dir := os.Getenv(fleetsshtest.PeerDirEnv); dir != "" {
		os.Exit(runWatchPeer(dir))
	}
	os.Exit(runtimeenv.Run(m.Run))
}
