package mcp

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/mcp/docs"
)

// PluginDoc represents a documentation topic contributed by a plugin.
type PluginDoc struct {
	Source      docs.SourceInfo
	PluginName  string                       // plugin that owns this topic
	Topic       string                       // topic name (without namespace prefix)
	Description string                       // one-line description
	Content     string                       // last successfully registered markdown body
	Path        string                       // plugin-relative path passed to ReadFile
	ReadFile    func(string) ([]byte, error) // live source reader; nil means snapshot-only
}

// DocsTool serves process documentation to LLM agents on demand.
type DocsTool struct {
	overrideDir string
	mu          sync.Mutex
	refresh     func() docs.TopicSetRefresh
	catalog     docs.TopicCatalog
	disabled    map[string]struct{} // plugins to filter out of list/get
}

// NewDocsTool creates a DocsTool. overrideDir is the path to check for
// user-provided overrides (e.g., ".weft/docs"). Pass "" to use only
// embedded defaults.
//
// Equivalent to NewDocsToolWithDisabled(overrideDir, nil).
func NewDocsTool(overrideDir string) *DocsTool {
	return NewDocsToolWithDisabled(overrideDir, nil)
}

// NewDocsToolWithDisabled is the disabled-aware constructor.
// Topics from the global plugin-topics registry (RegisterPluginTopicsFor) and
// per-tool plugin-doc bundles whose owning plugin appears in `disabled` are
// omitted from list and get responses. Pass nil to match legacy behavior.
func NewDocsToolWithDisabled(overrideDir string, disabled map[string]struct{}) *DocsTool {
	return &DocsTool{
		overrideDir: overrideDir,
		disabled:    disabled,
	}
}

// AddPluginDocs registers documentation topics contributed by a plugin.
// Topics appear in list output namespaced as "pluginname:topic".
//
// Topics from a plugin in the disabled set are dropped at registration time
// so neither list nor get can return them.
func (t *DocsTool) AddPluginDocs(pluginDocs []PluginDoc) {
	for _, pd := range pluginDocs {
		if _, skip := t.disabled[pd.PluginName]; skip {
			continue
		}
		source := pd.Source
		if source.Tier == "" {
			source.Tier = "legacy"
		}
		docs.RegisterPluginTopicWithSource(pd.PluginName, pd.Topic, pd.Description, pd.Content, pd.Path, pd.ReadFile, source)
	}
}

// SetTopicSetRefresh installs the bounded manifest refresh at app startup.
func (t *DocsTool) SetTopicSetRefresh(refresh func() docs.TopicSetRefresh) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refresh = refresh
}

// Definition returns the MCP tool schema for the docs tool.
func (t *DocsTool) Definition() gomcp.Tool {
	return gomcp.NewTool("docs",
		gomcp.WithDescription("Process documentation for release planning, design documents, task lifecycle, and more. Call with action=list to see available topics, or action=get with a topic name to retrieve the full guide."),
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Description("Operation to perform"),
			gomcp.Enum("list", "get"),
		),
		gomcp.WithString("topic",
			gomcp.Description("Topic name (required for get). Use action=list to see available topics."),
		),
	)
}

// Handle dispatches to list or get based on the action parameter.
func (t *DocsTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	action, _ := req.Params.Arguments["action"].(string)
	var status docs.TopicSetRefresh
	if (action == "list" || action == "get") && t.refresh != nil {
		status = t.refresh()
	}
	disabled := t.disabled
	if len(status.HiddenOwners) > 0 {
		disabled = make(map[string]struct{}, len(t.disabled)+len(status.HiddenOwners))
		maps.Copy(disabled, t.disabled)
		maps.Copy(disabled, status.HiddenOwners)
	}
	t.catalog = docs.SnapshotTopicCatalog(disabled)

	switch action {
	case "list":
		return t.handleList(status)
	case "get":
		topic, _ := req.Params.Arguments["topic"].(string)
		return t.handleGet(topic)
	default:
		return gomcp.NewToolResultError(fmt.Sprintf("unknown action: %q. Use list or get.", action)), nil
	}
}

func (t *DocsTool) handleList(status docs.TopicSetRefresh) (*gomcp.CallToolResult, error) {
	topics := t.catalog.Topics()
	var sb strings.Builder
	sb.WriteString("Available documentation topics:\n\n")
	for _, topic := range topics {
		fmt.Fprintf(&sb, "- **%s**: %s\n", topic.Name, topic.Description)
	}

	for _, topic := range t.catalog.QualifiedTopics() {
		fmt.Fprintf(&sb, "- **%s**: %s\n", topic.Name, topic.Description)
	}
	for _, line := range t.catalog.StatusLines(status) {
		fmt.Fprintln(&sb, line)
	}
	inventoryState, inventoryStamp := "INDETERMINATE", "unknown"
	if !status.InventorySnapshotAt.IsZero() {
		inventoryState, inventoryStamp = "SNAPSHOT", timefmt.Format(status.InventorySnapshotAt)
	}
	fmt.Fprintf(&sb, "Scope: %s plugin inventory snapshot_at=%s; registered manifests only; plugin discovery is a boot snapshot; checks detect directory-entry changes only; restart to rediscover plugins.\n", inventoryState, inventoryStamp)

	sb.WriteString("\nRetrieve a topic with: docs action=get topic=\"<name>\"")
	return gomcp.NewToolResultText(sb.String()), nil
}

func (t *DocsTool) handleGet(topic string) (*gomcp.CallToolResult, error) {
	if topic == "" {
		return gomcp.NewToolResultError("topic is required for get action. Use action=list to see available topics."), nil
	}

	// Check core topics first (disabled-aware).
	content, ok, err := t.catalog.GetForSurface(topic, t.overrideDir, docs.MCP)
	if err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}
	if ok {
		return gomcp.NewToolResultText(content), nil
	}

	names := []string{}
	for _, tp := range append(t.catalog.Topics(), t.catalog.QualifiedTopics()...) {
		names = append(names, tp.Name)
	}
	return gomcp.NewToolResultError(fmt.Sprintf("unknown topic: %q. Available: %s", topic, strings.Join(names, ", "))), nil
}
