package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/workspacebinding"
)

// workspaceDiscover is the discovery hook used by newWorkspaceAdapter. It is a
// package var (mirroring workerPluginDiscoverEnabled / daemonSchedulerDiscoverEnabled)
// so tests can inject a synthetic plugin set and exercise the source-precedence
// ownership resolution without depending on disk layout.
var workspaceDiscover = plugin.DiscoverEnabled

func init() {
	rootCmd.AddCommand(workspaceCmd)

	RegisterOutputFlag(workspaceListCmd)
	registerReadJSONFlag(workspaceListCmd)
	workspaceCmd.AddCommand(workspaceListCmd)

	workspaceCreateCmd.Flags().String("description", "", "workspace description")
	RegisterOutputFlag(workspaceCreateCmd)
	workspaceCmd.AddCommand(workspaceCreateCmd)

	RegisterOutputFlag(workspaceBindCmd)
	workspaceCmd.AddCommand(workspaceBindCmd)

	workspaceUnbindCmd.Flags().String("path", "", "Remove the binding at this exact stored path, from a healthy directory")
	RegisterOutputFlag(workspaceUnbindCmd)
	workspaceCmd.AddCommand(workspaceUnbindCmd)

	RegisterOutputFlag(workspaceResolveCmd)
	workspaceCmd.AddCommand(workspaceResolveCmd)

	RegisterOutputFlag(workspaceAssignCmd)
	workspaceCmd.AddCommand(workspaceAssignCmd)

	RegisterOutputFlag(workspaceUnassignCmd)
	workspaceCmd.AddCommand(workspaceUnassignCmd)
}

var workspaceCmd = &cobra.Command{
	Use:   "workspace",
	Short: "Manage workspaces",
	Long: `Manage workspaces for organizing projects across directories.

Workspaces group projects and bind to directories, so weft can automatically
resolve which workspace (and its projects) apply to the current directory.

Entity operations (list, create, assign, unassign) use the active storage plugin.
Local operations (bind, unbind, resolve) work offline.`,
}

// --- workspace types ---

// workspace represents an opaque entity returned by the active storage plugin.
type workspace struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

type workspaceBinding = workspacebinding.Binding
type workspaceBindings = workspacebinding.Bindings

// --- plugin entity commands ---

var workspaceListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all workspaces",
	RunE: func(cmd *cobra.Command, args []string) error {
		adapter, cleanup, err := newWorkspaceAdapter(true)
		if err != nil {
			return err
		}
		defer cleanup()

		result, err := adapter.send(cmd.Context(), "list", plugin.EntityRequest{Entity: "workspaces"})
		if err != nil {
			return fmt.Errorf("listing workspaces: %w", err)
		}

		var workspaces []workspace
		if err := unmarshalList(result, &workspaces); err != nil {
			return err
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			return f.PrintList(workspaces)
		}

		if len(workspaces) == 0 {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "No workspaces found. Run weft workspace create <name> to create one.")
			return err
		}

		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "ID\tNAME\tDESCRIPTION\tCREATED")
		for _, ws := range workspaces {
			created := ""
			if !ws.CreatedAt.IsZero() {
				created = ws.CreatedAt.Format("2006-01-02 15:04:05")
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
				ws.ID, ws.Name, ws.Description, created)
		}
		return w.Flush()
	},
}

var workspaceCreateCmd = &cobra.Command{
	Use:   "create <name>",
	Short: "Create a new workspace",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		description, _ := cmd.Flags().GetString("description")

		adapter, cleanup, err := newWorkspaceAdapter(false)
		if err != nil {
			return err
		}
		defer cleanup()

		body := map[string]string{"name": name}
		if description != "" {
			body["description"] = description
		}

		result, err := adapter.send(cmd.Context(), "create", plugin.EntityRequest{
			Entity: "workspaces",
			Body:   body,
		})
		if err != nil {
			return fmt.Errorf("creating workspace: %w", err)
		}

		var ws workspace
		if err := json.Unmarshal(result, &ws); err != nil {
			return fmt.Errorf("decoding workspace: %w", err)
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			return f.PrintItem(ws)
		}

		fmt.Printf("ID:          %s\n", ws.ID)
		fmt.Printf("Name:        %s\n", ws.Name)
		fmt.Printf("Description: %s\n", ws.Description)
		return nil
	},
}

var workspaceAssignCmd = &cobra.Command{
	Use:   "assign <workspace-name> <project-id>",
	Short: "Add a project to a workspace",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		wsName := args[0]
		projectID := args[1]

		adapter, cleanup, err := newWorkspaceAdapter(false)
		if err != nil {
			return err
		}
		defer cleanup()

		// plugin-owned-entity proxy: the EntityRequest body field names are the
		// storage plugin's OWNED entity schema for "workspace_assignments"
		// (identical in kind to the proxy-generated entity commands), not a
		// host-invented plugin-wire key. The host forwards them verbatim. The
		// entity is served by whichever SDLC storage plugin registers it — the
		// cloud plugin serves workspaces/workspace_assignments end-to-end, and
		// bundled weft-local serves the same entity schema. The lint's EntityRequest exemption
		// covers this composition.
		result, err := adapter.send(cmd.Context(), "create", plugin.EntityRequest{
			Entity: "workspace_assignments",
			Body: map[string]string{
				"workspace_name": wsName,
				"project_id":     projectID,
			},
		})
		if err != nil {
			return fmt.Errorf("assigning project to workspace: %w", err)
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			raw := result
			return f.PrintItem(raw)
		}

		fmt.Printf("Project %s assigned to workspace %q.\n", projectID, wsName)
		return nil
	},
}

var workspaceUnassignCmd = &cobra.Command{
	Use:   "unassign <workspace-name> <project-id>",
	Short: "Remove a project from a workspace",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		wsName := args[0]
		projectID := args[1]

		adapter, cleanup, err := newWorkspaceAdapter(false)
		if err != nil {
			return err
		}
		defer cleanup()

		_, err = adapter.send(cmd.Context(), "delete", plugin.EntityRequest{
			Entity: "workspace_assignments",
			Body: map[string]string{
				"workspace_name": wsName,
				"project_id":     projectID,
			},
		})
		if err != nil {
			return fmt.Errorf("unassigning project from workspace: %w", err)
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			return f.PrintItem(map[string]string{
				"workspace": wsName,
				"project":   projectID,
				"action":    "unassigned",
			})
		}

		fmt.Printf("Project %s removed from workspace %q.\n", projectID, wsName)
		return nil
	},
}

// --- local binding commands ---

var workspaceBindCmd = &cobra.Command{
	Use:   "bind <workspace-name>",
	Short: "Bind current directory to a workspace",
	Long: `Bind the current working directory to a workspace by name.

This creates a local mapping so that 'weft workspace resolve' can determine
which workspace applies when running commands from this directory.

Bindings are stored in ~/.weft/workspace-bindings.json.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("workspace name must not be blank")
		}

		dir, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("getting current directory: %w", err)
		}

		bindings, err := loadBindings()
		if err != nil {
			return err
		}

		canonical, common, err := workspaceDirectoryIdentity(dir)
		if err != nil {
			return err
		}
		kept := make([]workspaceBinding, 0, len(bindings.Bindings)+1)
		for _, b := range bindings.Bindings {
			if b.Path == canonical {
				continue
			}
			path, identity, err := workspaceBindingIdentity(b)
			if err != nil {
				slog.Warn("skipping invalid or unresolvable workspace binding", "path", b.Path, "name", b.Name)
				kept = append(kept, b)
				continue
			}
			if path == canonical || (common != "" && common == identity) {
				continue
			}
			kept = append(kept, b)
		}
		bindings.Bindings = append(kept, workspaceBinding{Name: name, Path: canonical, GitCommonDir: common})

		if err := saveBindings(bindings); err != nil {
			return err
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			return f.PrintItem(map[string]string{
				"workspace": name,
				"path":      dir,
				"action":    "bound",
			})
		}

		fmt.Printf("Bound %s to workspace %q.\n", dir, name)
		return nil
	},
}

var workspaceUnbindCmd = &cobra.Command{
	Use:   "unbind",
	Short: "Remove current directory binding",
	Long: `Remove the workspace binding for the current working directory.

After unbinding, 'weft workspace resolve' will no longer resolve a workspace
for this directory (unless a parent directory has a binding).

Use --path <stored-path> from a healthy directory to remove an invalid record
without resolving its target. The stored path is matched exactly.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("getting current directory: %w", err)
		}

		bindings, err := loadBindings()
		if err != nil {
			return err
		}

		canonical, common, err := workspaceDirectoryIdentity(dir)
		if err != nil {
			return err
		}
		target, err := cmd.Flags().GetString("path")
		if err != nil {
			return err
		}
		targeted := cmd.Flags().Changed("path")
		if targeted {
			dir = target
		}
		found := false
		filtered := make([]workspaceBinding, 0, len(bindings.Bindings))
		for _, b := range bindings.Bindings {
			if targeted {
				if b.Path == target {
					found = true
				} else {
					filtered = append(filtered, b)
				}
				continue
			}
			if b.Path == canonical {
				found = true
				continue
			}
			path, identity, err := workspaceBindingIdentity(b)
			if err != nil {
				slog.Warn("skipping invalid or unresolvable workspace binding", "path", b.Path, "name", b.Name)
				filtered = append(filtered, b)
				continue
			}
			if path == canonical || (common != "" && common == identity) {
				found = true
				continue
			}
			filtered = append(filtered, b)
		}

		if !found {
			f := NewFormatter(cmd)
			defer f.Done()
			if !f.IsText() {
				return f.PrintItem(map[string]string{
					"path":   dir,
					"action": "no_binding",
				})
			}
			fmt.Printf("No workspace binding for %s.\n", dir)
			return nil
		}

		bindings.Bindings = filtered
		if err := saveBindings(bindings); err != nil {
			return err
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			return f.PrintItem(map[string]string{
				"path":   dir,
				"action": "unbound",
			})
		}

		fmt.Printf("Removed workspace binding for %s.\n", dir)
		return nil
	},
}

var workspaceResolveCmd = &cobra.Command{
	Use:   "resolve",
	Short: "Show which workspace the current directory resolves to",
	Long: `Resolve the workspace for the current working directory.

Resolves the repository common directory, then non-Git ancestor bindings. Shows the
workspace name and bound directory if found.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("getting current directory: %w", err)
		}

		bindings, err := loadBindings()
		if err != nil {
			return err
		}

		binding, found, err := resolveWorkspaceBinding(dir, bindings.Bindings)
		if err != nil {
			return err
		}
		if found {
			f := NewFormatter(cmd)
			defer f.Done()
			if !f.IsText() {
				return f.PrintItem(map[string]string{"workspace": binding.Name, "bound_path": binding.Path, "cwd": dir})
			}
			fmt.Printf("Workspace: %s\n", binding.Name)
			if binding.Path != dir {
				fmt.Printf("Bound at:  %s\n", binding.Path)
			}
			return nil
		}

		f := NewFormatter(cmd)
		defer f.Done()
		if !f.IsText() {
			return f.PrintItem(map[string]string{
				"cwd":    dir,
				"action": "no_workspace",
			})
		}

		fmt.Println("No workspace binding found for this directory.")
		fmt.Printf("Try: weft workspace bind <name>\n")
		return nil
	},
}

// --- bindings file helpers ---

func bindingsFilePath(supplied ...runtimepath.Inputs) (string, error) {
	return workspacebinding.FilePath(supplied...)
}
func loadBindings(supplied ...runtimepath.Inputs) (*workspaceBindings, error) {
	return workspacebinding.Load(supplied...)
}
func saveBindings(b *workspaceBindings, supplied ...runtimepath.Inputs) error {
	return workspacebinding.Save(b, supplied...)
}
func workspaceDirectoryIdentity(dir string) (string, string, error) {
	return workspacebinding.DirectoryIdentity(dir)
}
func workspaceBindingIdentity(b workspaceBinding) (string, string, error) {
	return workspacebinding.BindingIdentity(b)
}
func resolveWorkspaceBinding(dir string, bindings []workspaceBinding) (workspaceBinding, bool, error) {
	return workspacebinding.ResolveBinding(dir, bindings)
}

// --- plugin adapter for workspace operations ---

// workspaceAdapter wraps the plugin storage adapter for workspace entity operations.
type workspaceAdapter struct {
	sa *storageclient.Client
}

// send dispatches a storage entity protocol request and returns the raw result.
func (a *workspaceAdapter) send(ctx context.Context, method string, req plugin.EntityRequest) (json.RawMessage, error) {
	return a.sa.Send(ctx, method, req)
}

// unmarshalList handles the remote API's paginated envelope or bare array responses.
func unmarshalList(data json.RawMessage, dest any) error {
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Items json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil {
		listData := envelope.Data
		if len(listData) == 0 {
			listData = envelope.Items
		}
		if len(listData) > 0 {
			return json.Unmarshal(listData, dest)
		}
	}
	return json.Unmarshal(data, dest)
}

// newWorkspaceAdapter creates a StorageAdapter connected to the active storage
// plugin. The returned cleanup closes the plugin manager this helper creates
// and must be deferred by callers.
func newWorkspaceAdapter(readOnly bool) (*workspaceAdapter, func(), error) {
	noop := func() {}

	// Resolve config.
	root := projectRoot()
	if err := requireProjectRoot(root); err != nil {
		return nil, noop, err
	}
	resolved, err := config.Resolve(root)
	if err != nil {
		return nil, noop, fmt.Errorf("loading config: %w", err)
	}

	// Initialize plugin system.
	pluginMgr := plugin.NewPluginManager()
	cleanup := func() { _ = pluginMgr.Close() }
	apiURL := getAPIURL()
	if err := resolveWorkspacePlugins(pluginMgr, root, apiURL, resolved.Config, readOnly); err != nil {
		cleanup()
		return nil, noop, fmt.Errorf("workspace plugin resolution: %w", err)
	}

	// Get the active storage plugin selected by ownership precedence.
	_, found := pluginMgr.PreferredPluginForComponent("storage")
	if !found {
		cleanup()
		return nil, noop, &NavigationalError{
			Err:        fmt.Errorf("no active storage plugin is configured for workspace operations"),
			Suggestion: "weft plugin list",
		}
	}

	componentRouter := plugin.NewComponentRouter(pluginMgr)
	sa := storageclient.New(componentRouter)

	return &workspaceAdapter{sa: sa}, cleanup, nil
}

// resolveWorkspacePlugins discovers, loads, activates, and reconciles plugin
// component ownership into the supplied PluginManager for the workspace CLI
// path. Ownership is resolved through the authoritative PluginManager.Reconcile
// so the ComponentRouter routes components (notably "storage") via the
// published ownership map (project > user/installed > embedded > bundled)
// instead of the legacy source-rank fallback scan. This mirrors app-boot
// ownership resolution (internal/app.bootStdioPlugins); without the Reconcile,
// pm.ownership stays empty and the router relies on the fallback path.
//
// Extracted from newWorkspaceAdapter so the discover -> load -> activate ->
// reconcile sequence is unit-testable with an injected plugin set.
func resolveWorkspacePlugins(pluginMgr *plugin.PluginManager, root, apiURL string, cfg *config.Config, readOnly bool) error {
	// Enablement policy (plugins_disabled) and activation both come from cfg,
	// so without it nothing may be discovered, loaded or activated.
	if cfg == nil {
		return fmt.Errorf("workspace plugin resolution: no resolved config")
	}
	selected := selectedStoreForRoot(root)
	var admission plugin.SelectedStoreReadAdmission
	var err error
	if readOnly {
		admission, err = plugin.PrepareSelectedStoreReadPolicy(root, selected, "storage", cfg)
		if err != nil {
			return err
		}
	}
	discovered, discoverErr := workspaceDiscover(root, cfg)
	if discoverErr != nil {
		return fmt.Errorf("plugin discovery: %w", discoverErr)
	}
	if len(discovered) == 0 {
		return nil
	}
	// snapshot is well-defined even for an empty plugin set
	// (BuildPluginConfigSnapshot handles it); discovered is non-empty here.
	snapshot := authconfig.BuildPluginConfigSnapshot(root, apiURL, cfg, discovered)
	// Pass the existing neutral storage location; each provider decides whether
	// it consumes local storage.
	discovered, err = plugin.AttachPluginEnvironment(discovered, selected, root, snapshot)
	if err != nil {
		return err
	}
	if loadErr := pluginMgr.Load(discovered); loadErr != nil {
		return fmt.Errorf("plugin loading: %w", loadErr)
	}
	if readOnly {
		if _, err := admission.Apply(pluginMgr); err != nil {
			return err
		}
	}
	if _, err := pluginMgr.Reconcile(snapshot); err != nil {
		return fmt.Errorf("plugin ownership reconcile: %w", err)
	}
	pluginMgr.ActivateFromConfig(cfg.Plugins)
	return nil
}
