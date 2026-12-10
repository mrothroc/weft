package cliartifact

import (
	"os"
	"path/filepath"
	"strings"
)

const shimEnv = "GO_WEFT_CLI_GO_SHIM"

// Called only by TestMain, before any parallel test can observe process state.
// Idle children read private handoff files only; they never inspect a checkout.
func installGoOwner() (func(), error) {
	noop := func() {}
	if os.Getenv(contextEnv) == "" || compiledBuildContext == "" {
		return noop, nil
	}
	c, err := readBuildHandoff()
	if err != nil {
		return noop, err
	}
	expected := c.Inputs[c.GoShim]
	hash, err := verifyFileDigest(c.GoShim, expected)
	if c.GoShim == "" || expected == "" || err != nil || hash != expected {
		return noop, unsupported("Go owner shim identity mismatch")
	}
	old, present := os.LookupEnv("PATH")
	if err := os.Setenv("PATH", ownerPath(c.GoShim, old)); err != nil {
		return noop, err
	}
	return func() {
		if present {
			_ = os.Setenv("PATH", old)
		} else {
			_ = os.Unsetenv("PATH")
		}
	}, nil
}
func ownerPath(shim, original string) string {
	directory := filepath.Dir(shim)
	if first, _, _ := strings.Cut(original, string(os.PathListSeparator)); first == directory {
		return original
	}
	return directory + string(os.PathListSeparator) + original
}
