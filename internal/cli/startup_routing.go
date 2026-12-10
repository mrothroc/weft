package cli

import (
	"io"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const questCatalogCommand = "quest"

type commandResolution struct {
	cmd, top       *cobra.Command
	remaining      []string
	err            error
	lookupOnly     bool
	leadingUsage   bool
	unresolvedHelp bool
}

func (resolved commandResolution) topName() string {
	return commandName(resolved.top)
}

func commandName(cmd *cobra.Command) string {
	if cmd == nil {
		return ""
	}
	return cmd.Name()
}

func topLevelCommand(root, cmd *cobra.Command) *cobra.Command {
	if cmd == nil || cmd == root {
		return nil
	}
	for cmd.Parent() != nil && cmd.Parent() != root {
		cmd = cmd.Parent()
	}
	return cmd
}

func resolveInvocation(root *cobra.Command, argv []string) commandResolution {
	root.InitDefaultHelpFlag()
	root.InitDefaultVersionFlag()
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	resolved := resolveCommand(root, argv)
	if resolved.cmd != root || resolved.err == nil {
		return resolved
	}
	// At the root, Find could not have removed any command words.
	flags := startupFlags(root, "leading-usage", startupUsageFlags(root))
	flags.SetInterspersed(false)
	flags.ParseErrorsAllowlist.UnknownFlags = true
	if flags.Parse(resolved.remaining) == nil && (startupBool(flags, "help") || startupBool(flags, "version")) {
		resolved.leadingUsage = true
		resolved.unresolvedHelp = startupBool(flags, "help")
		return resolved
	}
	declared := resolveDeclaredCommand(root, argv, []string{questCatalogCommand}, true)
	if declared.top != nil {
		return declared
	}
	// A not-yet-admitted tool may still have an explicit help request.
	// Record that intent without installing a command or changing the lookup.
	flags = startupFlags(root, "unresolved-help", startupUsageFlags(root))
	flags.ParseErrorsAllowlist.UnknownFlags = true
	resolved.unresolvedHelp = flags.Parse(resolved.remaining) == nil && startupBool(flags, "help")
	return resolved
}

func resolveCommand(root *cobra.Command, argv []string) commandResolution {
	cmd, remaining, err := root.Find(argv)
	return commandResolution{cmd: cmd, top: topLevelCommand(root, cmd), remaining: remaining, err: err}
}

// Use lookup-only declarations for commands absent from the executable tree.
// They never contribute handlers, even when a rejected name matches.
func resolveDeclaredCommand(root *cobra.Command, argv []string, names []string, includeCompletion bool) commandResolution {
	probe := &cobra.Command{Use: root.Name()}
	addStartupFlags(probe.Flags(), root.Flags())
	for _, name := range names {
		probe.AddCommand(&cobra.Command{Use: name})
	}
	if includeCompletion {
		probe.AddCommand(&cobra.Command{
			Use:                cobra.ShellCompRequestCmd,
			Aliases:            []string{cobra.ShellCompNoDescRequestCmd},
			DisableFlagParsing: true,
		})
	}
	resolved := resolveCommand(probe, argv)
	resolved.lookupOnly = true
	return resolved
}

func startupFlags(cmd *cobra.Command, name string, configure func(*pflag.FlagSet)) *pflag.FlagSet {
	flags := pflag.NewFlagSet(name, pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if configure != nil {
		configure(flags)
	}
	cmd.InheritedFlags() // Merge inherited definitions into Flags.
	addStartupFlags(flags, cmd.Flags())
	return flags
}

func addStartupFlags(dst, src *pflag.FlagSet) {
	src.VisitAll(func(flag *pflag.Flag) {
		if dst.Lookup(flag.Name) != nil {
			return
		}
		clone := *flag
		clone.Changed = false
		clone.Value = ignoredStartupFlagValue{flag.Value}
		dst.AddFlag(&clone)
	})
}

func startupUsageFlags(cmd *cobra.Command) func(*pflag.FlagSet) {
	return func(flags *pflag.FlagSet) {
		helpShorthand := "h"
		if help := cmd.Flags().Lookup("help"); help != nil {
			helpShorthand = help.Shorthand
		}
		flags.BoolP("help", helpShorthand, false, "")
		if version := cmd.Flags().Lookup("version"); version != nil {
			flags.BoolP("version", version.Shorthand, false, "")
		}
	}
}

func startupBool(flags *pflag.FlagSet, name string) bool {
	value, _ := flags.GetBool(name)
	return value
}

type ignoredStartupFlagValue struct{ pflag.Value }

func (ignoredStartupFlagValue) Set(string) error { return nil }
