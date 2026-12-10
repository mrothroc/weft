package process

import (
	"gopkg.in/yaml.v3"
	"strings"
	"testing"
)

func TestExecutionTimeoutLoaderRoundTrip(t *testing.T) {
	def, err := ParseProcessYAML([]byte(executionFixture("{session_affinity: alpha, execution_timeout: 90m}")))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := yaml.Marshal(def.States["alpha"].Execution)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "execution_timeout: 1h30m0s") {
		t.Fatalf("timeout lost: %s", raw)
	}
}
func TestExecutionTimeoutSettingValidation(t *testing.T) {
	for _, v := range []string{"null", "0s", "-1s", "garbage", "999999999999999999999h", "7", "[]"} {
		t.Run(v, func(t *testing.T) {
			if _, err := ParseProcessYAML([]byte(executionFixture("{session_affinity: alpha, execution_timeout: " + v + "}"))); err == nil {
				t.Fatal("invalid execution timeout accepted")
			}
		})
	}
}
