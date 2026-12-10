//go:build unix

package cli

import (
	"os"
	"reflect"
	"testing"
)

func TestExplicitHeavyFixturesOwnEnvironment(t *testing.T) {
	before := os.Environ()
	first := newEnrollmentFixtureExplicit(t)
	second := newEnrollmentFixtureExplicit(t)
	if first.root == second.root || first.inputs.Home == second.inputs.Home || first.inputs.RuntimeDir == second.inputs.RuntimeDir || first.inputs.AuthorityDir == second.inputs.AuthorityDir {
		t.Fatal("enrollment fixtures share mutable state")
	}
	cfg := first.seed(t)
	if cfg.Path == "" {
		t.Fatal("explicit enrollment fixture not initialized")
	}
	inputs := captureFixtureInputs()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executionCredentialProjectExplicit(t, &inputs, self, true, true)
	if !reflect.DeepEqual(before, os.Environ()) {
		t.Fatal("explicit fixture changed parent environment")
	}
}
