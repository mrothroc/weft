//go:build unix

package cli

import "testing"

func TestM0WorkspaceRecoveryGlobalScopeBeforeAuthority(t *testing.T) {
	for _, name := range []string{"recovery-list", "recovery-reclaim"} {
		t.Run(name, func(t *testing.T) {
			command, _, err := rootCmd.Find([]string{"workspace", name})
			if err != nil || command.Name() != name || command.PersistentPreRunE == nil {
				t.Fatalf("missing recovery command with overriding persistent hook: %v", err)
			}
			// Probe during real parsing, before either the overriding hook or RunE can
			// open the authority. No initApp/command enrollment has run at this point.
			m0ObserveExecuteEffect(t, []string{"workspace", name})
		})
	}
}
