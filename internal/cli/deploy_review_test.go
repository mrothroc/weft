package cli

import "testing"

func TestAuthAPIKeyUsesCapturedInputs(t *testing.T) {
	assertEntryInputCall(t, "internal/cli/auth.go", "initAuthApp", "LookupEnv", "\"WEFT_API_KEY\"")
}

func TestStartupAPIKeyUsesCapturedInputs(t *testing.T) {
	for _, entry := range []string{"initializeApp", "registerStartupPluginCommands", "runMCP"} {
		t.Run(entry, func(t *testing.T) {
			assertEntryInputCall(t, "internal/cli/root.go", entry, "LookupEnv", "\"WEFT_API_KEY\"")
		})
	}
}
