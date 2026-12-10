//go:build !weft_test_host

package workerscope

// testHostBuild is false in every ordinary build, including release hosts.
const testHostBuild = false
