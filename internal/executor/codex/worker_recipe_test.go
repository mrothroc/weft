package codex

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/cliexec"
)

func TestWorkerAdapterRejectsMalformedRecipe(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "empty"},
		{name: "missing-stdin", args: []string{"exec", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary, record := managedArgvFake(t)
			adapter := &cliexec.CLIExecutor{Binary: binary, Args: tc.args, Stdin: true, PrepareArgs: prepareWorkerArgs}
			before := append([]string(nil), adapter.Args...)
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("malformed recipe panicked: %v", recovered)
				}
				if !reflect.DeepEqual(adapter.Args, before) {
					t.Error("refusal mutated shared recipe")
				}
				if _, err := os.Stat(record); !os.IsNotExist(err) {
					t.Errorf("malformed recipe launched a process: %v", err)
				}
			}()
			events, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
			if events != nil {
				for range events {
				}
			}
			if err == nil || !strings.Contains(err.Error(), "worker recipe must end with stdin marker") {
				t.Errorf("expected malformed-recipe error, got %v", err)
			}
		})
	}
}
