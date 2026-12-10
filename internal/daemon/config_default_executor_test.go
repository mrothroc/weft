package daemon

import "testing"

func TestDefaultExecutorValidation(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"unknown", "default_executor: missing\n", `default_executor "missing" does not name a configured executor`},
		{"replaced", "executors: [{name: custom, adapter: pi, max_concurrent: 1}]\ndefault_executor: pi\n", `default_executor "pi" does not name a configured executor`},
		{"preset", "enabled_executors: [pi]\ndefault_executor: pi\n", ""},
		{"custom", "executors: [{name: custom, adapter: pi, max_concurrent: 1}]\ndefault_executor: custom\n", ""},
		{"empty", "default_executor: ''\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeDaemonFixture(t, root, tc.body)
			cfg, err := LoadConfig(root)
			if err != nil {
				t.Fatal(err)
			}
			err = cfg.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || err.Error() != tc.want {
				t.Fatalf("Validate = %v, want %s", err, tc.want)
			}
		})
	}
}
