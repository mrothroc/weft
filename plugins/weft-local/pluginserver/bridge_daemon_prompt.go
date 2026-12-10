package pluginserver

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// The prompt-context protocol wire contract (prompt_extract / prompt_augment
// + the param/result structs) is the shared declaration in
// internal/daemon/daemonproto — imported by these handlers AND the host
// client (internal/cli/daemon_worker_prompt_backend.go) so the two sides
// cannot drift. The contract is FROZEN: the cloud SDLC plugin implements the
// same two methods with identical JSON so the host worker's neutral
// PromptContextExtractor behaves equivalently in both modes. The plugin owns
// the task-spec field layout; the host forwards opaque bytes.

// daemonPromptBackend serves the prompt-context protocol from inside the plugin
// process by delegating to the SDLC workflow.PromptContextExtractor — the same
// shape-aware extractor the host would otherwise have had to import in-process.
// Holding the extractor here (a plugin-internal import, legal in pluginserver)
// is what lets internal/cli + core/worker stay domain-neutral.
type daemonPromptBackend struct {
	extractor worker.PromptContextExtractor
}

// RegisterDaemonPromptHandlers wires the prompt_extract + prompt_augment
// handlers onto the "daemon" component. Returns the components registered
// (["daemon"]) for the InitResponse merge. The plugin argument is accepted for
// symmetry with the other Register* funcs; the extractor is stateless so it is
// constructed directly.
func RegisterDaemonPromptHandlers(r *Registry, _ *weftlocal.Plugin) []string {
	b := &daemonPromptBackend{extractor: workflow.NewPromptContextExtractor()}
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodPromptExtract, b.handlePromptExtract)
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodPromptAugment, b.handlePromptAugment)
	return []string{daemonproto.ComponentDaemon}
}

func (b *daemonPromptBackend) handlePromptExtract(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.PromptExtractParams
	if err := daemonproto.DecodeParams(params, &p, "prompt"); err != nil {
		return nil, err
	}
	fields := b.extractor.Extract([]byte(p.TaskSpec))
	return daemonproto.MarshalResult(daemonproto.PromptExtractResult{
		Title:           fields.Title,
		Description:     fields.Description,
		Acceptance:      fields.Acceptance,
		AcceptanceBlock: fields.AcceptanceBlock,
	}, "prompt")
}

func (b *daemonPromptBackend) handlePromptAugment(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.PromptAugmentParams
	if err := daemonproto.DecodeParams(params, &p, "prompt"); err != nil {
		return nil, err
	}
	updated := b.extractor.Augment([]byte(p.TaskSpec), p.TaskID, p.Title, p.AugmentedDescription)
	return daemonproto.MarshalResult(daemonproto.PromptAugmentResult{TaskSpec: json.RawMessage(updated)}, "prompt")
}
