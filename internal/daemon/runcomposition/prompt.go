package runcomposition

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// This file is the host-side, DOMAIN-NEUTRAL prompt-context provider. It
// implements core/worker.PromptContextExtractor by routing extraction and
// augmentation to the active plugin over the daemon.* stdio protocol
// (daemon.prompt_extract / daemon.prompt_augment). It imports only core/worker,
// internal/plugin and the stdlib — NO plugins/weft-local. This is what lets
// core/worker stop sniffing the SDLC task-spec field layout in-process.
//
// The plugin owns the spec field layout (nested task envelope vs. flat task_*
// fields); the host forwards opaque task-spec bytes and the neutral
// preamble-prefixed description and trusts whatever spec the plugin returns.

// The prompt-context wire contract (prompt_extract / prompt_augment + the
// param/result structs) is the shared declaration in
// internal/daemon/daemonproto — imported by this client AND the plugin
// handlers (plugins/weft-local/pluginserver/bridge_daemon_prompt.go) so the
// two sides cannot drift.

// pluginPromptContextBackend implements core/worker.PromptContextExtractor by
// routing to the plugin's daemon.prompt_* handlers.
type pluginPromptContextBackend struct {
	router DaemonRouter
}

// NewPluginPromptContextBackend builds a protocol-backed prompt-context
// extractor over the given daemon router.
func NewPluginPromptContextBackend(router DaemonRouter) worker.PromptContextExtractor {
	return &pluginPromptContextBackend{router: router}
}

var _ worker.PromptContextExtractor = (*pluginPromptContextBackend)(nil)
var _ worker.PromptCapabilityObserver = (*pluginPromptContextBackend)(nil)

// Extract returns the neutral prompt fields the plugin pulled from the spec. On
// any routing/decode failure it degrades to zero-valued fields, matching the
// PromptContextExtractor contract (Extract must never error).
func (b *pluginPromptContextBackend) Extract(taskSpec []byte) worker.PromptFields {
	if b == nil {
		return worker.PromptFields{}
	}
	params := daemonproto.PromptExtractParams{TaskSpec: rawSpec(taskSpec)}
	var res daemonproto.PromptExtractResult
	if err := b.route(daemonproto.MethodPromptExtract, params, &res); err != nil {
		return worker.PromptFields{}
	}
	return worker.PromptFields{
		Title:           res.Title,
		Description:     res.Description,
		Acceptance:      res.Acceptance,
		AcceptanceBlock: res.AcceptanceBlock,
	}
}

// Augment asks the plugin to inject augmentedDescription into the spec in the
// correct shape and returns the updated spec. On any routing/decode failure it
// returns the input taskSpec unchanged so the lease is never corrupted.
func (b *pluginPromptContextBackend) Augment(taskSpec []byte, taskID, title, augmentedDescription string) []byte {
	if b == nil {
		return taskSpec
	}
	params := daemonproto.PromptAugmentParams{
		TaskSpec:             rawSpec(taskSpec),
		TaskID:               taskID,
		Title:                title,
		AugmentedDescription: augmentedDescription,
	}
	var res daemonproto.PromptAugmentResult
	if err := b.route(daemonproto.MethodPromptAugment, params, &res); err != nil {
		return taskSpec
	}
	if len(res.TaskSpec) == 0 || string(res.TaskSpec) == "null" {
		return taskSpec
	}
	return []byte(res.TaskSpec)
}

// route sends a prompt request over the daemon component and decodes the
// result. Transport/framing lives in the shared routeDaemonMethod helper.
func (b *pluginPromptContextBackend) route(method string, params any, out any) error {
	return route(b.router, method, params, out)
}

// rawSpec wraps the opaque task-spec bytes for the wire, substituting JSON null
// for an empty/absent spec so the param always carries valid JSON.
func rawSpec(taskSpec []byte) json.RawMessage {
	if len(taskSpec) == 0 {
		return json.RawMessage("null")
	}
	return json.RawMessage(taskSpec)
}

// ObservePromptCapabilities captures the selected bindings used by this backend.
// Routers without the metadata port provide no declarations.
func (b *pluginPromptContextBackend) ObservePromptCapabilities(ctx context.Context, components []string) (map[string][]string, func(context.Context) error, error) {
	if b == nil || absentDaemonRouter(b.router) {
		return nil, nil, nil
	}
	r, ok := b.router.(interface {
		Binding(string) plugin.ComponentBinding
		ValidateBindings(string) error
	})
	if !ok {
		return nil, nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if err := r.ValidateBindings("prompt capabilities"); err != nil {
		return nil, nil, err
	}
	captured := make(map[string]plugin.ComponentBinding, len(components))
	out := make(map[string][]string, len(components))
	for _, component := range components {
		if _, seen := captured[component]; seen {
			continue
		}
		binding := r.Binding(component)
		if err := binding.Validate(); err != nil {
			return nil, nil, err
		}
		captured[component] = binding
		for _, capability := range binding.Capabilities {
			out[component] = append(out[component], capability.Name)
		}
	}
	validate := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.ValidateBindings("prompt capabilities"); err != nil {
			return err
		}
		for component, old := range captured {
			next := r.Binding(component)
			if !old.Same(next) {
				return &plugin.DaemonBindingsChangedError{Surface: "prompt capabilities", OldOwner: old.Owner, NewOwner: next.Owner, Reason: old.ChangeReason(next)}
			}
			if err := next.Validate(); err != nil {
				return err
			}
		}
		return nil
	}
	return out, validate, nil
}
