package app

import (
	"context"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

type noProjectStoreKey struct{}
type projectWriteAdmissionKey struct{}
type adhocSourceRootKey struct{}

// WithAdhocSourceRoot names the git/engine checkout for a foreground ad hoc
// composition whose projectRoot is a keyed run-state store, not the source.
func WithAdhocSourceRoot(ctx context.Context, root string) context.Context {
	return context.WithValue(ctx, adhocSourceRootKey{}, root)
}

func adhocSourceRoot(ctx context.Context) string {
	root, _ := ctx.Value(adhocSourceRootKey{}).(string)
	return root
}

type projectlessAdmission struct {
	refusal *plugin.ProtocolError
	blocked []mcp.Tool
}

func WithNoProjectStore(ctx context.Context, refusal *plugin.ProtocolError, blocked ...mcp.Tool) context.Context {
	return context.WithValue(ctx, noProjectStoreKey{}, projectlessAdmission{refusal: refusal, blocked: blocked})
}

func WithProjectWriteAdmission(ctx context.Context, prepare func() error) context.Context {
	return context.WithValue(ctx, projectWriteAdmissionKey{}, prepare)
}

// Discover the static inventory without extracting bundled executables.
func discoverProjectlessPlugins() ([]plugin.DiscoveredPlugin, error) {
	return plugin.DiscoverAllIncludingDisabledReadOnly("", true)
}

func projectlessBundleTools(inventory []plugin.DiscoveredPlugin, disabled []string, refusal *plugin.ProtocolError, blocked []mcp.Tool) ([]mcp.Tool, error) {
	questTool, err := coreQuestToolDeclaration()
	if err != nil {
		return nil, err
	}
	off := plugin.DisabledSetFromConfig(disabled)
	ownership := plugin.ProjectedPublicationOwners(inventory, off)
	seen := map[string]bool{questTool.Name: true}
	tools := []mcp.Tool{mcp.RefuseProjectTool(gomcp.Tool{
		Name: questTool.Name, Description: questTool.Description,
		RawInputSchema: []byte(`{"type":"object","additionalProperties":true}`),
	}, refusal)}
	for _, tool := range blocked {
		name := tool.Definition().Name
		if !seen[name] {
			seen[name] = true
			tools = append(tools, tool)
		}
	}
	for _, dp := range inventory {
		manifest := dp.Manifest
		if _, disabled := off[manifest.Name]; disabled || manifest.Bundle == nil || !plugin.AdmitBundlePublication(manifest, ownership) {
			continue
		}
		for _, declaration := range manifest.Bundle.Tools {
			if seen[declaration.Name] {
				continue
			}
			seen[declaration.Name] = true
			tools = append(tools, mcp.RefuseProjectTool(gomcp.Tool{
				Name: declaration.Name, Description: declaration.Description,
				RawInputSchema: []byte(`{"type":"object","additionalProperties":true}`),
			}, refusal))
		}
	}
	return tools, nil
}
