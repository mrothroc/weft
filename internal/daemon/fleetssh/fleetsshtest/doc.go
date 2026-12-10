// Package fleetsshtest runs a real, unprivileged, same-UID OpenSSH server for
// fleet tests on darwin and linux. Its forced command re-executes the calling
// test binary with PeerDirEnv set, so each test package's TestMain can serve
// a fleet peer from the fixture directory.
package fleetsshtest

// PeerDirEnv names the fixture directory in the forced peer's environment.
const PeerDirEnv = "WEFT_FLEET_TEST_PEER_DIR"
