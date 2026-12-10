package daemon

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExecutorExecutionTimeoutConfig(t *testing.T) {
	cfg, _, err := parseConfigData([]byte("executors: [{name: native, adapter: codex, max_concurrent: 1, execution_timeout: 90m}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg.ExecutionDefaults()["native"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"execution_timeout":5400000000000`) {
		t.Fatalf("executor timeout dropped from frozen defaults: %s", raw)
	}
}

func TestExecutorExecutionTimeoutTypesAndSnapshot(t *testing.T) {
	for _, v := range []string{"null", "0s", "-1s", "bad", "7", "[]"} {
		t.Run(v, func(t *testing.T) {
			if _, _, err := parseConfigData([]byte("executors: [{name: native, adapter: codex, execution_timeout: " + v + "}]\n")); err == nil {
				t.Fatal("invalid timeout accepted")
			}
		})
	}
	cfg, _, err := parseConfigData([]byte("execution_timeout: 30m\nexecutors: [{name: native, adapter: codex, execution_timeout: 90m}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	frozen := cfg.ExecutionDefaults()
	clone := frozen.Clone()
	*cfg.Executors[0].ExecutionTimeout = 1
	if *frozen["native"].ExecutionTimeout != 5400000000000 {
		t.Fatal("snapshot shared authored timeout")
	}
	*clone["native"].ExecutionTimeout = 2
	if *frozen["native"].ExecutionTimeout != 5400000000000 {
		t.Fatal("clone shared snapshot timeout")
	}
}
