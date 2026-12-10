package cli

import (
	"os"
	"slices"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func registerStartupForTest(args []string, inputs runtimepath.ProcessInputs) error {
	db, explicit := dbSelectionFromArgs(args)
	return registerStartupPluginCommands(resolveInvocation(rootCmd, args), db, explicit, inputs)
}

func startupRoutingFixture(t *testing.T) *cobra.Command {
	t.Helper()
	previous := rootCmd
	rootCmd = &cobra.Command{Use: "cli", Version: "test"}
	t.Cleanup(func() { rootCmd = previous })
	addStartupFlags(rootCmd.PersistentFlags(), previous.PersistentFlags())
	projects := &cobra.Command{Use: "projects"}
	projectList := &cobra.Command{Use: "list", Run: routingNoop}
	projectCreate := &cobra.Command{Use: "create", Run: routingNoop}
	projectCreate.Flags().String("name", "", "")
	projects.AddCommand(projectList, projectCreate)
	rootCmd.AddCommand(projects)
	for _, group := range []struct {
		parent *cobra.Command
		leaves []*cobra.Command
	}{
		{docsCmd, []*cobra.Command{docsGetCmd}},
		{workerCmd, []*cobra.Command{workerStartCmd, workerRegisterCmd, workerLivenessCmd, workerEscalationsCmd}},
		{schedulerCmd, []*cobra.Command{schedulerStartCmd}},
	} {
		parent := &cobra.Command{Use: group.parent.Name()}
		for _, original := range group.leaves {
			leaf := &cobra.Command{Use: original.Name(), Annotations: original.Annotations, Run: routingNoop}
			addStartupFlags(leaf.Flags(), original.LocalNonPersistentFlags())
			parent.AddCommand(leaf)
		}
		rootCmd.AddCommand(parent)
	}
	return rootCmd
}

func routingNoop(*cobra.Command, []string) {}

func TestStartupRoutingFlagFree(t *testing.T) {
	root := startupRoutingFixture(t)
	for _, tc := range []struct {
		path       []string
		register   bool
		skipInHook bool
	}{
		{[]string{"projects", "list"}, true, false},
		{[]string{"projects", "create"}, true, false},
		{[]string{"docs", "get"}, false, true},
		{[]string{"worker", "start", "-d"}, false, true},
		{[]string{"worker", "register"}, false, true},
		{[]string{"worker", "liveness"}, false, false},
		{[]string{"worker", "escalations"}, false, false},
		{[]string{"scheduler", "start"}, false, true},
	} {
		cmd, _, err := root.Find(tc.path)
		if err != nil || cmd == root {
			t.Fatalf("%v: fixture lookup = %v, %v", tc.path, cmd, err)
		}
		if got := shouldRegisterStartupPluginCommands(resolveInvocation(root, tc.path)); got != tc.register {
			t.Errorf("%v: startup registration = %t, want %t", tc.path, got, tc.register)
		}
		if got := appInitSkipped(cmd); got != tc.skipInHook {
			t.Errorf("%v: parsed hook skips App = %t, want %t", tc.path, got, tc.skipInHook)
		}
	}
	t.Log("flag-free startup and parsed-hook App routes match the baseline")
}

func TestStartupRoutingWithLeadingValuedFlags(t *testing.T) {
	root := startupRoutingFixture(t)
	if f := root.PersistentFlags().Lookup("db"); f == nil || f.NoOptDefVal != "" {
		t.Fatal("fixture is missing the required-value root flag db")
	}
	for _, tc := range []struct {
		path     []string
		register bool
	}{
		{[]string{"projects", "list"}, true},
		{[]string{"projects", "create"}, true},
		{[]string{"docs", "get"}, false},
		{[]string{"worker", "start", "-d"}, false},
		{[]string{"worker", "register"}, false},
		{[]string{"scheduler", "start"}, false},
	} {
		baseline := shouldRegisterStartupPluginCommands(resolveInvocation(root, tc.path))
		if baseline != tc.register {
			t.Fatalf("%v: baseline startup registration = %t, want %t", tc.path, baseline, tc.register)
		}
		cmd, _, err := root.Find(tc.path)
		if err != nil || cmd == root {
			t.Fatalf("%v: fixture lookup = %v, %v", tc.path, cmd, err)
		}
		root.PersistentFlags().VisitAll(func(flag *pflag.Flag) {
			assertLeadingValuedRouting(t, root, cmd, tc.path, baseline, flag)
		})
		cmd.LocalNonPersistentFlags().VisitAll(func(flag *pflag.Flag) {
			assertLeadingValuedRouting(t, root, cmd, tc.path, baseline, flag)
		})
	}
}

func assertLeadingValuedRouting(t *testing.T, root, cmd *cobra.Command, path []string, baseline bool, flag *pflag.Flag) {
	t.Helper()
	if flag.NoOptDefVal != "" {
		return
	}
	value := flag.DefValue
	if flag.Value.Type() == "string" && value == "" {
		value = "sample"
	}
	if flag.Name == "name" {
		value = "worker"
	}
	for _, form := range []struct {
		name   string
		prefix []string
	}{
		{"separate", []string{"--" + flag.Name, value}},
		{"equals", []string{"--" + flag.Name + "=" + value}},
	} {
		args := slices.Concat(form.prefix, path)
		t.Run(cmd.CommandPath()+"/"+flag.Name+"/"+form.name, func(t *testing.T) {
			resolved := resolveInvocation(root, args)
			if resolved.err != nil || resolved.cmd != cmd {
				t.Fatalf("Cobra resolved %v to %v, %v", args, resolved.cmd, resolved.err)
			}
			flags := startupFlags(cmd, "acceptance", nil)
			if err := flags.Parse(resolved.remaining); err != nil || !flags.Changed(flag.Name) {
				t.Fatalf("Cobra remainder %v did not accept %s: %v", resolved.remaining, flag.Name, err)
			}
			if got := shouldRegisterStartupPluginCommands(resolved); got != baseline {
				t.Errorf("%v: startup registration = %t, flag-free = %t", args, got, baseline)
			}
		})
	}
}

// The process suite runs this on a fresh command tree. Registering real proxy
// shapes reparents static subcommands, so keep it out of the shared test tree.
func TestStartupRoutingCatalogInventory(t *testing.T) {
	if os.Getenv("GO_STARTUP_ROUTING_CATALOG") != "1" {
		t.Skip("run by the isolated startup routing process test")
	}
	if err := bootstrapEmbeddedProxyTools([]string{"worker", "start"}); err != nil {
		t.Fatal(err)
	}
	ensureDispatchCompatibilityCommand()
	total := 0
	var walk func(*cobra.Command, []string)
	walk = func(cmd *cobra.Command, path []string) {
		if cmd.Runnable() && !cmd.DisableFlagParsing && !commandOnlyDisplaysHelp(cmd) {
			baseline := shouldRegisterStartupPluginCommands(resolveInvocation(rootCmd, path))
			cmd.LocalNonPersistentFlags().VisitAll(func(flag *pflag.Flag) {
				if flag.NoOptDefVal == "" {
					total++
					assertLeadingValuedRouting(t, rootCmd, cmd, path, baseline, flag)
				}
			})
		}
		for _, child := range cmd.Commands() {
			walk(child, slices.Concat(path, []string{child.Name()}))
		}
	}
	walk(rootCmd, nil)
	if total == 0 {
		t.Fatal("static and embedded inventory contained no local valued flags")
	}
	t.Logf("checked both leading spellings for %d local flag and command pairs", total)
}

func TestStartupResolutionPhases(t *testing.T) {
	root := startupRoutingFixture(t)
	projects, _, _ := root.Find([]string{"projects"})
	projects.Aliases = []string{"records"}
	for _, tc := range []struct {
		name                  string
		argv                  []string
		top                   string
		register, help, probe bool
	}{
		{"root", nil, "", false, true, false},
		{"root help", []string{"--help"}, "", false, true, false},
		{"help operand", []string{"help", "projects"}, "help", false, true, false},
		{"help false", []string{"projects", "list", "--help=false"}, "projects", true, false, false},
		{"short help", []string{"projects", "list", "-vh"}, "projects", false, true, false},
		{"help spelled as a value", []string{"--name", "--help", "projects", "create"}, "projects", true, false, false},
		{"root terminator", []string{"--", "projects", "list"}, "", false, false, false},
		{"leaf terminator", []string{"projects", "list", "--", "--help"}, "projects", true, false, false},
		{"proxy alias", []string{"records", "list"}, "projects", true, false, false},
		{"unresolved proxy action", []string{"projects", "late", "--sample", "value"}, "projects", true, false, false},
		{"unresolved proxy help", []string{"projects", "late", "-h"}, "projects", false, true, false},
		{"unknown", []string{"unregistered"}, "", true, false, false},
		{"unknown with explicit help", []string{"unregistered", "--help"}, "", false, false, false},
		{"unknown with help false", []string{"unregistered", "--help=false"}, "", true, false, false},
		{"unknown help after terminator", []string{"unregistered", "--", "--help"}, "", true, false, false},
		{"unknown with leading help", []string{"--help", "unregistered"}, "", false, false, false},
		{"script completion", []string{"completion", "bash"}, "completion", false, false, false},
		{"live completion", []string{"__complete", "projects", "list", ""}, "__complete", true, false, true},
		{"completion alias", []string{"--db=inert", "__completeNoDesc", "projects", ""}, "__complete", true, false, true},
		{"late core route", []string{"quest", "status"}, "quest", true, false, true},
		{"late core valued space", []string{"--workstream", "work", "quest", "status"}, "quest", true, false, true},
		{"late core valued equals", []string{"--workstream=work", "quest", "status"}, "quest", true, false, true},
		{"late core leading root value", []string{"--db", "work", "quest", "status"}, "quest", true, false, true},
		{"late core leading root equals", []string{"--db=work", "quest", "status"}, "quest", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved := resolveInvocation(root, tc.argv)
			if got := resolved.topName(); got != tc.top || resolved.lookupOnly != tc.probe {
				t.Errorf("top = %q, lookup-only = %t, want %q, %t", got, resolved.lookupOnly, tc.top, tc.probe)
			}
			if got := startupHelpRequested(resolved); got != tc.help {
				t.Errorf("startup help = %t, want %t", got, tc.help)
			}
			if got := shouldRegisterStartupPluginCommands(resolved); got != tc.register {
				t.Errorf("startup registration = %t, want %t", got, tc.register)
			}
			if tc.top == "quest" && commandRequiresStorageReady(resolved.topName()) {
				t.Error("late core route requires provider storage readiness")
			}
		})
	}
	for _, name := range []string{"quest", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd} {
		if cmd, _, _ := root.Find([]string{name}); cmd != root {
			t.Errorf("lookup declaration %q leaked into the executable tree", name)
		}
	}
	late := &cobra.Command{Use: "late", Run: routingNoop}
	late.Flags().String("sample", "", "")
	projects.AddCommand(late)
	if got := resolveInvocation(root, []string{"--sample", "value", "projects", "late"}); got.cmd != late || got.lookupOnly {
		t.Fatalf("registered action did not replace the partial lookup: %+v", got)
	}
}

func TestWorkerStartupUsesResolvedPrivateFlags(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		headless bool
	}{
		{[]string{"worker", "start", "--headless-worker-id", "fixture"}, true},
		{[]string{"--config=daemon.yaml", "worker", "start", "--headless-worker-id=fixture"}, true},
		{[]string{"worker", "list", "--headless-worker-id=fixture"}, false},
		{[]string{"worker", "start", "--config", "--headless-worker-id=fixture"}, false},
		{[]string{"worker", "start", "--", "--headless-worker-id=fixture"}, false},
		{[]string{"--", "worker", "start", "--headless-worker-id=fixture"}, false},
	} {
		resolved := resolveInvocation(rootCmd, tc.args)
		if got := isHeadlessStartupInvocation(resolved); got != tc.headless {
			t.Errorf("%v: detached child = %t, want %t", tc.args, got, tc.headless)
		}
	}
	for _, args := range [][]string{
		{"--db=unused", "worker", "start", "--headless-log-collector", "--headless-log-path", "relative"},
		{"worker", "start", "--headless-log-path", "--headless-log-collector"},
		{"worker", "start", "--", "--headless-log-collector"},
	} {
		if handled, err := workerCollectorInvocation(resolveInvocation(rootCmd, args), args); handled || err != nil {
			t.Errorf("%v: entered the private collector frame: handled=%t, err=%v", args, handled, err)
		}
	}
}
