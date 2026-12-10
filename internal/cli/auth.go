package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// errNoAuthPlugin is the canonical error returned when no plugin provides auth.
var errNoAuthPlugin = fmt.Errorf("no authentication plugin available; install a plugin that provides the auth component")

func init() {
	rootCmd.AddCommand(authCmd)

	authLoginCmd.Flags().String("token", "", "auth token (optional; omit to use browser login)")
	authCmd.AddCommand(authLoginCmd)
	authCmd.AddCommand(authLogoutCmd)

	authStatusCmd.Flags().Bool("verbose", false, "show additional session details")
	authStatusCmd.Flags().Bool("diagnose", false, "show CLI/MCP auth path and permission diagnostics without printing token contents")
	authCmd.AddCommand(authStatusCmd)

	authCmd.AddCommand(authRefreshCmd)
	authCmd.AddCommand(authTokenCmd)
}

var authCmd = &cobra.Command{
	Use:   "auth",
	Short: "Manage authentication",
}

var authLoginCmd = &cobra.Command{
	Use:   "login",
	Short: "Log in with the active authentication provider",
	Long:  "Log in via browser (default) or paste a token (--token). Browser login opens a URL and waits for the OAuth callback.",
	RunE: func(cmd *cobra.Command, args []string) error {
		if authconfig.Load(projectRoot()).APIURL == "" {
			if names := authconfig.DisabledAuthURLProviders(projectRoot()); len(names) > 0 {
				return fmt.Errorf("auth login unavailable: enable plugin %s by removing it from plugins_disabled", strings.Join(names, ", "))
			}
		}
		mgr, cleanup, err := requireAuthPlugin(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()

		token, _ := cmd.Flags().GetString("token")

		// Paste-token flow: backward compatible.
		if token != "" {
			session, loginErr := mgr.LoginWithToken(cmd.Context(), token)
			if loginErr != nil {
				return fmt.Errorf("login failed: %v", loginErr)
			}
			email := session.Email
			if email == "" {
				email = "(opaque token)"
			}
			fmt.Printf("Logged in as %s\n", email)
			return nil
		}

		// Browser login flow via plugin.
		session, loginErr := mgr.Login(cmd.Context(), os.Stdout)
		if loginErr != nil {
			var reporting interface{ ErrorKind() string }
			if errors.As(loginErr, &reporting) && reporting.ErrorKind() == "login_continuation_report_failed" {
				return loginErr
			}
			return fmt.Errorf("login failed: %v", loginErr)
		}
		if session == nil {
			// Setup was acknowledged and its skipped continuation already reported.
			return nil
		}

		fmt.Printf("Logged in as %s\n", session.Email)
		return nil
	},
}

var authLogoutCmd = &cobra.Command{
	Use:   "logout",
	Short: "Log out and clear stored credentials",
	RunE: func(cmd *cobra.Command, args []string) error {
		mgr, cleanup, err := requireAuthPlugin(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()

		if err := mgr.Logout(cmd.Context()); err != nil {
			return fmt.Errorf("logout failed: %v", err)
		}
		fmt.Println("Logged out.")
		return nil
	},
}

var authStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show current authentication status",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		src, err := authSourceFactory(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = src.Close() }()

		diagnose, _ := cmd.Flags().GetBool("diagnose")
		if !src.HasAuthPlugin() {
			status, err := src.AuthStatus(ctx, diagnose)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(status)
		}

		verbose, _ := cmd.Flags().GetBool("verbose")
		session, sessionErr := src.Auth().GetSession(ctx)
		if sessionErr != nil {
			fmt.Println("Not logged in.")
			if diagnose {
				printAuthDiagnostics()
			}
			return nil
		}

		fmt.Printf("Logged in as %s\n", session.Email)

		// Show the active tenant when the session encodes one. Failing
		// to resolve is silent — the original "Logged in / Expires /
		// Token valid" lines must still print so the command is useful
		// for opaque or pre-multi-tenant tokens.
		if resolved := resolveTenantFromSession(session); resolved.OK {
			fmt.Printf("Tenant: %s\n", resolved.TenantID)
		} else if len(resolved.Candidates) > 1 {
			fmt.Printf("Tenant: <ambiguous: %s>\n", strings.Join(resolved.Candidates, ", "))
		}

		if !session.ExpiresAt.IsZero() {
			fmt.Printf("Expires: %s\n", session.ExpiresAt.Format("2006-01-02 15:04:05"))
		}
		fmt.Printf("Token valid: %v\n", session.IsValid())

		if verbose {
			fmt.Printf("User ID: %s\n", session.UserID)
			if session.RefreshToken != "" {
				fmt.Printf("Auth method: browser\n")
				fmt.Printf("Refresh token: present\n")
			} else {
				fmt.Printf("Auth method: token\n")
			}
		}
		if diagnose {
			printAuthDiagnostics()
		}

		return nil
	},
}

func printAuthDiagnostics() {
	root := projectRoot()
	resolved, _ := config.Resolve(root)
	diag := authconfig.BuildDiagnostics(root, resolved)
	fmt.Println("Diagnostics:")
	fmt.Printf("  Project root: %s\n", diag.ProjectRoot)
	fmt.Printf("  Active config: %s (%s, mode=%s)\n", diag.ActiveConfigPath, diag.ActiveConfigScope, diag.Mode)
	printAuthPathState("  User config", diag.UserConfig)
	printAuthPathState("  Project config", diag.ProjectConfig)
	if diag.ResolvedAuthTokenPath != "" {
		fmt.Printf("  Resolved auth token path: %s\n", diag.ResolvedAuthTokenPath)
		if diag.AuthTokenPathState != nil {
			printAuthPathState("  Auth token path", *diag.AuthTokenPathState)
		}
	} else {
		fmt.Println("  Resolved auth token path: <not configured>")
	}
	fmt.Println("  Environment:")
	for _, key := range []string{"WEFT_AUTH_TOKEN_PATH", "WEFT_API_URL", "WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_TENANT_ID"} {
		fmt.Printf("    %s: present=%v\n", key, diag.Environment[key])
	}
	if len(diag.SuggestedRepairs) > 0 {
		fmt.Println("  Suggested repairs:")
		for _, repair := range diag.SuggestedRepairs {
			fmt.Printf("    - %s\n", repair)
		}
	}
}

func printAuthPathState(label string, state authconfig.PathState) {
	if state.Path == "" {
		fmt.Printf("%s: <not configured>\n", label)
		return
	}
	fmt.Printf("%s: %s exists=%v readable=%v writable=%v", label, state.Path, state.Exists, state.Readable, state.Writable)
	if !state.Exists {
		fmt.Printf(" parent_writable=%v", state.ParentWritable)
	}
	// When the platform access probe is existence-only (Windows has no
	// access(2); ACLs are not consulted), readable/writable above reflect only
	// that the path exists. Surface the probe method so an operator never reads
	// readable=true / writable=true as a verified permission. On unix the probe
	// is a real access(2) syscall, so the default "syscall" label is omitted to
	// keep the common-case output uncluttered.
	if state.AccessCheck != "" && state.AccessCheck != "syscall" {
		fmt.Printf(" access_check=%s", state.AccessCheck)
	}
	if state.Error != "" {
		fmt.Printf(" error=%q", state.Error)
	}
	fmt.Println()
}

var authRefreshCmd = &cobra.Command{
	Use:   "refresh",
	Short: "Refresh the authentication token",
	RunE: func(cmd *cobra.Command, args []string) error {
		mgr, cleanup, err := requireAuthPlugin(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()

		// GetValidToken triggers auto-refresh if expired.
		_, tokenErr := mgr.GetValidToken(cmd.Context())
		if tokenErr != nil {
			return fmt.Errorf("refresh failed: %v", tokenErr)
		}

		session, sessionErr := mgr.GetSession(cmd.Context())
		if sessionErr != nil {
			return fmt.Errorf("reading session after refresh: %v", sessionErr)
		}

		// timefmt-format-allow: human-readable CLI output, not a SQLite column
		fmt.Printf("Token refreshed, valid until %s\n", session.ExpiresAt.Format(time.RFC3339))
		return nil
	},
}

var authTokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Print the current bearer token to stdout",
	Long:  "Prints the current valid bearer token to stdout for use in scripts. Refreshes automatically if expired. Exits with error if not authenticated.",
	RunE: func(cmd *cobra.Command, args []string) error {
		mgr, cleanup, err := requireAuthPlugin(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()

		token, err := mgr.GetValidToken(cmd.Context())
		if err != nil {
			return fmt.Errorf("not authenticated: %v\nRun 'weft auth login' to authenticate", err)
		}

		fmt.Print(token)
		return nil
	},
}

// authSource provides the auth client and plugin detection needed by auth
// commands. The default implementation creates a full App; tests can substitute
// a lightweight mock.
type authSource interface {
	Auth() auth.Client
	AuthStatus(context.Context, bool) (map[string]any, error)
	HasAuthPlugin() bool
	Close() error
}

// authSourceFactory creates the authSource used by auth commands. Tests
// override this to inject a mock without filesystem dependencies.
var authSourceFactory func(context.Context) (authSource, error) = defaultAuthSourceFactory

func defaultAuthSourceFactory(ctx context.Context) (authSource, error) {
	return initAuthApp(ctx, newInvocation().inputs)
}

// requireAuthPlugin initializes the plugin system and returns an auth client
// with plugin-based auth wired in. Returns errNoAuthPlugin if no plugin
// provides the auth component. The caller must invoke the returned cleanup
// function to shut down the plugin system.
func requireAuthPlugin(ctx context.Context) (auth.Client, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	src, err := authSourceFactory(context.WithValue(ctx, authProviderRequiredKey{}, true))
	if err != nil {
		return nil, nil, err
	}

	if !src.HasAuthPlugin() {
		_ = src.Close()
		return nil, nil, errNoAuthPlugin
	}

	client := src.Auth()
	cleanup := func() { _ = src.Close() }
	return client, cleanup, nil
}

type authProviderRequiredKey struct{}

// initAuthApp constructs an App for auth commands (login, logout, status,
// refresh, token). Auth state is owned by whichever plugin provides the auth
// component; this helper only starts the normal app/plugin routing stack.
//
// app-construction paths:
//  1. app.New — used by initApp (PersistentPreRunE), mcpCmd, and this helper.
//  2. daemon worker — see internal/cli/daemon_worker.go (plugin-free).
func initAuthApp(ctx context.Context, inputs runtimepath.ProcessInputs) (*app.App, error) {
	location := projectFor(inputs)
	root := location.root

	resolved, err := config.Resolve(root)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}

	capReg := capability.New()
	capReg.Register(capability.Capability{
		Name: "storage:local", Category: capability.Storage,
		Trust: capability.TrustLocal, Source: "core",
		Label: "Data stored in local SQLite database",
	})
	apiKey, _ := inputs.LookupEnv("WEFT_API_KEY")
	store, apiURL := "", ""
	if root == "" {
		ctx = app.WithNoProjectStore(ctx, location.storeRefusal(""))
	} else {
		store, apiURL = selectedStoreForRoot(root), authconfig.AuthAPIURL(root)
		admission, err := prepareAuthStoreReadPolicy(root, store, resolved.Config)
		// Account operations need an active auth provider. Carry the store
		// refusal to the storage provider without applying it to account access.
		requiresAuth, _ := ctx.Value(authProviderRequiredKey{}).(bool)
		if err != nil && (!requiresAuth || selectedStoreRefusal(err) == nil) {
			return nil, err
		}
		ctx = app.WithStandaloneStoreReadPolicy(ctx, admission)
	}
	application, err := app.NewWithContext(ctx, store, root, resolved, nil, apiURL, apiKey, capReg, false, true, explicitDBSelection(), inputs)
	if err != nil {
		return nil, fmt.Errorf("initializing application: %w", err)
	}

	return application, nil
}

func prepareAuthStoreReadPolicy(root, store string, cfg *config.Config) (plugin.SelectedStoreReadAdmission, error) {
	admission, err := plugin.PrepareSelectedStoreReadPolicy(root, store, "storage", cfg)
	if refusal := selectedStoreRefusal(err); refusal != nil && refusal.Uninitialized {
		// Auth does not read the project store. An uninitialized project still
		// supports account operations, while the provider retains its read refusal.
		return admission, nil
	}
	return admission, err
}
