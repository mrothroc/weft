package pluginserver

import "testing"

func TestAdhocReferenceLegacyUpgradeThenRealTaskEffects(t *testing.T) {
	t.Parallel()
	f := newCoordFixture(t, true)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.adapter.Execute(t.Context(), f.request(t, "progress"))
	if err != nil || receipt.Phase == "refused" {
		t.Fatalf("upgraded progress=%+v %v", receipt, err)
	}
	if err := f.adapter.UnlockTask(t.Context(), f.task, "fixture-actor"); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	receipt, err = f.adapter.Execute(t.Context(), f.request(t, "release"))
	if err != nil || receipt.Phase != "closed" {
		t.Fatalf("upgraded release=%+v %v", receipt, err)
	}
	if f.count(t, "adhoc_task_guards") != 0 {
		t.Fatal("upgrade retained released guard")
	}
}
