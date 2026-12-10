package runcomposition

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

type promptBindingRouter struct {
	promptCapabilityErrorRouter
	binding plugin.ComponentBinding
	err     error
}

func (r *promptBindingRouter) Binding(string) plugin.ComponentBinding { return r.binding }
func (r *promptBindingRouter) ValidateBindings(string) error          { return r.err }
func TestPromptBackendCapabilitySnapshot(t *testing.T) {
	// An absent owner has no executing provider; the synthetic declaration below
	// exercises snapshot copying without starting a subprocess.
	r := &promptBindingRouter{binding: plugin.ComponentBinding{Component: "policy", Capabilities: []plugin.CapabilityDecl{{Name: "sample:record", Trust: "local"}}}}
	b := &pluginPromptContextBackend{router: r}
	caps, validate, err := b.ObservePromptCapabilities(t.Context(), []string{"policy"})
	if err != nil || validate == nil {
		t.Fatalf("observation: %v", err)
	}
	r.binding.Capabilities[0].Name = "changed"
	if caps["policy"][0] != "sample:record" {
		t.Fatal("capability snapshot aliases declaration")
	}
	r.binding.Source = "changed"
	if err := validate(t.Context()); !plugin.IsDaemonRestartRequired(err) {
		t.Fatalf("binding change must require restart: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := b.ObservePromptCapabilities(canceled, []string{"policy"}); err == nil {
		t.Fatal("canceled observation accepted")
	}
	absent := &pluginPromptContextBackend{router: promptCapabilityErrorRouter{}}
	caps, validate, err = absent.ObservePromptCapabilities(t.Context(), []string{"policy"})
	if len(caps) != 0 || validate != nil || err != nil {
		t.Fatal("legacy router granted capabilities")
	}
}

type promptCapabilityErrorRouter struct{}

func (promptCapabilityErrorRouter) RouteDaemon(context.Context, *plugin.Request) (*plugin.Response, error) {
	return nil, context.DeadlineExceeded
}

func TestPromptBackendFactoryRetainsObserver(t *testing.T) {
	extractor := NewPluginPromptContextBackend(promptCapabilityErrorRouter{})
	capabilities := Capabilities{Prompts: extractor}
	for _, value := range []worker.PromptContextExtractor{extractor, capabilities.PromptExtractor()} {
		observer, ok := value.(worker.PromptCapabilityObserver)
		if !ok {
			t.Fatal("shared factory or ad hoc composition erased observer")
		}
		caps, validate, err := observer.ObservePromptCapabilities(t.Context(), []string{"policy"})
		if len(caps) != 0 || validate != nil || err != nil {
			t.Fatal("metadata-free factory invented support")
		}
	}
}

type countedPromptBindingRouter struct {
	promptBindingRouter
	reads int
}

func (r *countedPromptBindingRouter) Binding(component string) plugin.ComponentBinding {
	r.reads++
	return r.promptBindingRouter.Binding(component)
}
func TestPromptCapabilitiesDeduplicateComponents(t *testing.T) {
	r := &countedPromptBindingRouter{promptBindingRouter: promptBindingRouter{binding: plugin.ComponentBinding{Component: "policy", Capabilities: []plugin.CapabilityDecl{{Name: "fixture:capability", Trust: "local"}}}}}
	b := &pluginPromptContextBackend{router: r}
	caps, validate, err := b.ObservePromptCapabilities(t.Context(), []string{"policy", "policy"})
	if err != nil || validate == nil || len(caps["policy"]) != 1 || r.reads != 1 {
		t.Fatalf("duplicate component observed: caps=%v reads=%d err=%v", caps, r.reads, err)
	}
	if err := validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r.reads != 2 {
		t.Fatalf("duplicate component revalidated: %d", r.reads)
	}
}
