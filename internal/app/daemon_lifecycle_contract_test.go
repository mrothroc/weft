package app

import (
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
)

func TestLifecycleNegotiationCarriesPinnedProviderName(t *testing.T) {
	root := characterizationAppIsolation(t)
	pm, router, _ := bindingFixture(t, root, false)
	if _, e := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); e != nil {
		t.Fatal(e)
	}
	b := resolveBindingFixture(t, root, router)
	named, ok := b.Deps.LocalEnqueuer.(interface{ ProviderName() string })
	if !ok || named.ProviderName() != "owner-a" {
		t.Fatal("lifecycle refusal would lose the pinned provider identity")
	}
}
