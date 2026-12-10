//go:build weft_test_host

package workerscope

// testHostBuild marks a host compiled by a test build owner. Test mode is a
// compile-time property there, so a scrubbed child environment cannot leave it.
const testHostBuild = true
