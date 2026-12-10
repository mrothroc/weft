package cli

import "github.com/spf13/pflag"

// DispatchFlag describes a local flag on the registered dispatch command.
type DispatchFlag struct {
	Name, Type, Default, Usage string
}

// TasksDispatchReference reads a fresh dispatch command without booting the app.
func TasksDispatchReference() (string, []DispatchFlag) {
	cmd := newTasksDispatchCommand()
	var flags []DispatchFlag
	cmd.LocalNonPersistentFlags().VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden {
			flags = append(flags, DispatchFlag{flag.Name, flag.Value.Type(), flag.DefValue, flag.Usage})
		}
	})
	return "weft " + tasksDispatchParent + " " + cmd.Use, flags
}
