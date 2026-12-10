package app

import "testing"

func TestDaemonAdmissionScopeUsesPinnedOwner(t *testing.T) {
	root := characterizationAppIsolation(t)
	_, router, _ := bindingFixture(t, root, false)
	bindings := resolveBindingFixture(t, root, router)
	if bindings.Mode.Owner == "" || bindings.Deps.AdmissionScope != bindings.Mode.Owner {
		t.Fatalf("admission scope=%q pinned owner=%q", bindings.Deps.AdmissionScope, bindings.Mode.Owner)
	}
}
