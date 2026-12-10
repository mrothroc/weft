package cli

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

func pluginInstallCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install <name-or-path>",
		Short: "Install a plugin from the registry or a local directory",
		Long: `Install a plugin by name (from the remote registry) or by local path.

If the argument contains a path separator or points to a directory, it is
treated as a local install. Otherwise it is looked up in the remote plugin
registry.

Use name@version syntax to pin a specific version (e.g. <name>@1.2.0).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			source := args[0]
			forceFlag, _ := cmd.Flags().GetBool("force")
			projectFlag, _ := cmd.Flags().GetBool("project")
			registryURL, _ := cmd.Flags().GetString("registry")
			noBuildFlag, _ := cmd.Flags().GetBool("no-build")
			noSyncFlag, _ := cmd.Flags().GetBool("no-sync-assets")
			expectedSourceSHA, _ := cmd.Flags().GetString("source-sha256")

			// Determine install destination base.
			var pluginsDir string
			if projectFlag {
				location := boundProject()
				projectDir, err := location.pluginInstallBase()
				if err != nil {
					return err
				}
				if err := location.prepareWrite(); err != nil {
					return err
				}
				pluginsDir = projectDir
			} else {
				home, err := os.UserHomeDir()
				if err != nil {
					return fmt.Errorf("getting home directory: %w", err)
				}
				pluginsDir = plugin.UserPluginDirectory(home)
			}

			// Decide: local path or registry name.
			var installErr error
			if isLocalPath(source) {
				installErr = installFromLocal(source, pluginsDir, forceFlag, !noBuildFlag)
			} else {
				installErr = installFromRegistry(source, pluginsDir, registryURL, expectedSourceSHA, forceFlag)
			}
			if installErr != nil {
				return installErr
			}

			// After a successful install, refresh managed client assets for
			// the clients the user has already onboarded so a newly active
			// plugin's declared skills/slash-commands land (and any superseded
			// ones are pruned) without a manual `weft install`. This is the
			// only place `projectFlag` and both install branches converge, and
			// hooking here keeps the unit tests that call installFromLocal /
			// installFromRegistry directly free of asset I/O.
			if !noSyncFlag {
				runPostChangeAssetSync()
			}

			// Print the plugin's declared post_install NOTICE, if any. This is
			// a declarative message (zero execution) and is independent of the
			// asset-sync opt-out above — the two mechanisms are distinct.
			if name, hooks := installedPluginHooks(source, pluginsDir); hooks != nil {
				printLifecycleNotice("post-install", name, hooks.PostInstall)
			}
			return nil
		},
	}
	cmd.Flags().Bool("force", false, "overwrite existing plugin")
	cmd.Flags().Bool("project", false, "install to project-local plugins directory")
	cmd.Flags().String("registry", "", "custom registry URL (default: "+coreplugin.DefaultRegistryURL+")")
	cmd.Flags().Bool("no-build", false, "skip building from source even when a Go source layout is detected")
	cmd.Flags().String("source-sha256", "", "expected hex SHA-256 of the source archive for source-fallback installs; verified before build")
	cmd.Flags().Bool("no-sync-assets", false, "skip refreshing managed client assets (skills/slash-commands) for already-configured AI clients after install")
	return cmd
}

// isLocalPath returns true if source looks like a local path rather than a
// plugin name (contains separator or is an existing directory).
func isLocalPath(source string) bool {
	if strings.ContainsRune(source, filepath.Separator) || strings.HasPrefix(source, ".") {
		return true
	}
	info, err := os.Stat(source)
	return err == nil && info.IsDir()
}

// installFromLocal copies a local plugin source directory into pluginsDir/<name>.
//
// When buildIfGoSource is true and the source dir matches the Go-plugin layout
// (go.mod + cmd/<plugin-name>/main.go), the installer runs `go build` first and
// copies the produced binary into the staging area at bin/<plugin-name>. This
// removes the need for the operator to run `make build` + `cp dist/<name>
// ~/.weft/plugins/<name>/bin/<name>` by hand on every iteration.
//
// Source dirs that have a go.mod but no matching cmd/<plugin-name>/main.go are
// treated as a misconfiguration and the install errors out without writing a
// partial state — better to fail loudly than to ship a manifest-only install of
// a stdio plugin that has no binary.
//
// Source dirs with no go.mod fall through to the previous behavior: the
// manifest and any declared assets are copied as-is.
func installFromLocal(sourcePath, pluginsDir string, force, buildIfGoSource bool) error {
	localManifest, err := loadLocalInstallManifest(sourcePath)
	if err != nil {
		return err
	}
	manifest := localManifest.Manifest

	destDir := filepath.Join(pluginsDir, manifest.Name)

	if err := os.MkdirAll(filepath.Dir(destDir), 0755); err != nil {
		return fmt.Errorf("creating plugins directory: %w", err)
	}

	tmpDir, err := os.MkdirTemp(filepath.Dir(destDir), ".install-*")
	if err != nil {
		return fmt.Errorf("creating temp directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if err := copyDir(sourcePath, tmpDir); err != nil {
		return fmt.Errorf("copying plugin: %w", err)
	}
	if localManifest.PackageManifest != nil {
		if err := hydrateLocalPackageInstall(sourcePath, tmpDir, localManifest.PackageManifest); err != nil {
			return err
		}
	}

	// Optionally build the binary from source when this is a stdio plugin
	// with a Go source layout. Build BEFORE the atomic rename so any failure
	// leaves the previous install (if any) untouched.
	if buildIfGoSource && manifest.Transport == "stdio" {
		if _, ok := detectGoSourceLayout(sourcePath, manifest.Name); ok {
			_, _ = fmt.Fprintf(installOutput, "Building plugin %q from source at %s...\n", manifest.Name, sourcePath)
			builtPath, err := buildGoPluginBinary(sourcePath, manifest.Name)
			if err != nil {
				return fmt.Errorf("building plugin from source: %w", err)
			}
			if err := installBuiltBinary(builtPath, tmpDir, manifest.Name); err != nil {
				return fmt.Errorf("installing built binary: %w", err)
			}
			_, _ = fmt.Fprintf(installOutput, "Built %s\n", builtPath)
		} else if _, err := os.Stat(filepath.Join(sourcePath, "go.mod")); err == nil {
			// go.mod present but no cmd/<name>/main.go — surface the
			// misconfiguration. Without this, the installer would silently
			// fall back to manifest-only and the stdio plugin would fail at
			// handshake with a less obvious "binary not found" error.
			expected := filepath.Join("cmd", manifest.Name, "main.go")
			return fmt.Errorf("source has go.mod but expected %s for plugin %q (rename the cmd directory, fix manifest.name, or pass --no-build)", expected, manifest.Name)
		}
	}

	if _, err := os.Stat(destDir); err == nil {
		if !force {
			return fmt.Errorf("plugin %q already installed at %s (use --force to overwrite)", manifest.Name, destDir)
		}
	}
	if err := coreplugin.AtomicReplaceDir(tmpDir, destDir); err != nil {
		return fmt.Errorf("installing plugin: %w", err)
	}

	_, _ = fmt.Fprintf(installOutput, "Installed plugin %q (%s) to %s\n", manifest.Name, manifest.Version, destDir)
	return nil
}

type localInstallManifest struct {
	Manifest        *plugin.Manifest
	PackageManifest *plugin.PackageManifest
}

func loadLocalInstallManifest(sourcePath string) (*localInstallManifest, error) {
	jsonPath := filepath.Join(sourcePath, "plugin.json")
	if data, err := os.ReadFile(jsonPath); err == nil {
		pm, err := plugin.ParsePackageManifest(data)
		if err != nil {
			return nil, err
		}
		manifest := pm.ToManifest()
		if manifest.Transport == "stdio" {
			binary, err := plugin.SelectPlatformBinary(pm)
			if err != nil {
				return nil, err
			}
			manifest.Binary = binary
		}
		return &localInstallManifest{Manifest: manifest, PackageManifest: pm}, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("reading plugin.json: %w", err)
	}

	manifestPath := filepath.Join(sourcePath, "plugin.yaml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("reading plugin.yaml: %w", err)
	}

	manifest, err := plugin.ParseManifest(data)
	if err != nil {
		return nil, err
	}
	return &localInstallManifest{Manifest: manifest}, nil
}

func hydrateLocalPackageInstall(sourcePath, installDir string, pm *plugin.PackageManifest) error {
	if pm.Bundle == nil {
		return nil
	}
	for _, tool := range pm.Bundle.Tools {
		if tool.SchemaPath == "" {
			continue
		}
		installPath := filepath.Join(installDir, filepath.FromSlash(tool.SchemaPath))
		if !pathWithinDir(installDir, installPath) {
			return fmt.Errorf("tool %q schema_path %q escapes the install directory", tool.Name, tool.SchemaPath)
		}
		if _, err := os.Stat(installPath); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("checking installed schema for tool %q: %w", tool.Name, err)
		}

		sourceFile, err := findLocalInstallAsset(sourcePath, tool.SchemaPath)
		if err != nil {
			return fmt.Errorf("resolving schema_path for tool %q: %w", tool.Name, err)
		}
		if err := copyLocalInstallFile(sourceFile, installPath); err != nil {
			return fmt.Errorf("copying schema_path for tool %q: %w", tool.Name, err)
		}
	}
	return nil
}

// pathWithinDir reports whether path is dir or lies inside dir after both
// are cleaned, guarding against "../" path-traversal escapes.
func pathWithinDir(dir, path string) bool {
	cleanDir := filepath.Clean(dir)
	cleanPath := filepath.Clean(path)
	return cleanPath == cleanDir || strings.HasPrefix(cleanPath, cleanDir+string(os.PathSeparator))
}

func findLocalInstallAsset(sourcePath, manifestPath string) (string, error) {
	cleanManifestPath := filepath.FromSlash(manifestPath)
	for dir := sourcePath; ; dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, cleanManifestPath)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && pathWithinDir(sourcePath, candidate) {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}

	base := filepath.Base(sourcePath)
	manifestSlash := filepath.ToSlash(manifestPath)
	prefix := base + "/"
	if idx := strings.LastIndex(manifestSlash, prefix); idx >= 0 {
		suffix := filepath.FromSlash(manifestSlash[idx+len(prefix):])
		candidate := filepath.Join(sourcePath, suffix)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && pathWithinDir(sourcePath, candidate) {
			return candidate, nil
		}
	}

	return "", fmt.Errorf("%s not found within %s", manifestPath, sourcePath)
}

func copyLocalInstallFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, info.Mode())
}

func installFromRegistry(nameArg, pluginsDir, registryURL, expectedSourceSHA string, force bool) error {
	// Parse name@version syntax.
	name, version := coreplugin.ParseNameVersion(nameArg)

	// Check if already installed (unless --force).
	destDir := filepath.Join(pluginsDir, name)
	if !force {
		if _, err := os.Stat(destDir); err == nil {
			return fmt.Errorf("plugin %q already installed at %s (use --force to overwrite)", name, destDir)
		}
	}

	rc := coreplugin.NewRegistryClient(registryURL)
	_, _ = fmt.Fprintf(installOutput, "Fetching plugin index from %s...\n", rc.URL)

	index, err := rc.FetchIndex()
	if err != nil {
		return fmt.Errorf("fetching registry: %w", err)
	}

	var entry *coreplugin.RegistryEntry
	if version != "" {
		entry = index.LookupVersion(name, version)
		if entry == nil {
			return WrapWithSuggestion(
				fmt.Errorf("plugin %q version %q not found in registry", name, version),
				"weft plugin list",
			)
		}
	} else {
		entry = index.Lookup(name)
		if entry == nil {
			return WrapWithSuggestion(
				fmt.Errorf("plugin %q not found in registry", name),
				"weft plugin list",
			)
		}
	}

	_, _ = fmt.Fprintf(installOutput, "Installing %s (%s)...\n", entry.Name, entry.Version)
	if srcURL, ok := entry.SourceFallbackURL(runtime.GOOS, runtime.GOARCH); ok {
		return installFromRegistrySource(entry, srcURL, pluginsDir, expectedSourceSHA, force, nil)
	}
	if err := coreplugin.Install(entry, pluginsDir, nil); err != nil {
		return err
	}

	// Read back the installed manifest to report components.
	comps := readInstalledComponents(filepath.Join(pluginsDir, entry.Name))
	if len(comps) > 0 {
		_, _ = fmt.Fprintf(installOutput, "Installed plugin %q (%s) to %s\n  Components: %s\n",
			entry.Name, entry.Version, filepath.Join(pluginsDir, entry.Name),
			strings.Join(comps, ", "))
		return nil
	}

	_, _ = fmt.Fprintf(installOutput, "Installed plugin %q (%s) to %s\n", entry.Name, entry.Version, filepath.Join(pluginsDir, entry.Name))
	return nil
}

func readInstalledComponents(pluginDir string) []string {
	if data, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json")); err == nil {
		if pm, parseErr := plugin.ParsePackageManifest(data); parseErr == nil {
			return pm.ToManifest().EnabledComponents()
		}
	}
	if data, err := os.ReadFile(filepath.Join(pluginDir, "plugin.yaml")); err == nil {
		if manifest, parseErr := plugin.ParseManifest(data); parseErr == nil {
			return manifest.EnabledComponents()
		}
	}
	return nil
}

func installFromRegistrySource(entry *coreplugin.RegistryEntry, srcURL, pluginsDir, expectedSourceSHA string, force bool, httpClient *http.Client) error {
	extractDir, digest, err := coreplugin.DownloadSourceArchive(srcURL, "", httpClient)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(extractDir) }()

	if expectedSourceSHA != "" {
		if !strings.EqualFold(expectedSourceSHA, digest) {
			return fmt.Errorf("source archive checksum mismatch for plugin %q: got %s, want %s", entry.Name, digest, expectedSourceSHA)
		}
		_, _ = fmt.Fprintf(installOutput, "Verified source archive SHA-256 for plugin %q: %s\n", entry.Name, digest)
	} else {
		_, _ = fmt.Fprintf(installOutput, `WARNING: Building plugin %q from an unverified source archive.
  Source URL: %s
  Archive SHA-256: %s
  This source archive is NOT integrity-verified against the registry.
  Installing executes arbitrary code during the build.
  To verify, obtain the expected SHA-256 out of band (e.g. from the plugin
  author's release notes) and re-run with --source-sha256 <expected-hex>;
  the install aborts if it does not match the archive above.
`, entry.Name, srcURL, digest)
	}

	return installFromLocal(extractDir, pluginsDir, force, true)
}
