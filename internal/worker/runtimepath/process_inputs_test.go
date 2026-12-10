package runtimepath

import (
	"os"
	"testing"
)

func TestProcessInputsRefreshAcrossInvocations(t *testing.T) {
	t.Setenv(Env, "")
	var previous ProcessInputs
	for n := 0; n < 2; n++ {
		home, cwd := t.TempDir(), t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Chdir(cwd)
		inputs := CaptureProcess()
		physical, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if inputs.Paths.Home != home || inputs.WorkingDir != physical || inputs.WorkingDirErr != nil {
			t.Fatalf("stale invocation: %+v", inputs)
		}
		layout, err := inputs.Paths.Layout()
		if err != nil {
			t.Fatal(err)
		}
		want, werr := Resolve("", home)
		if werr != nil {
			t.Fatal(werr)
		}
		if layout.Root != want.Root {
			t.Fatalf("wrong runtime owner: %s", layout.Root)
		}
		if n > 0 && (previous.Paths.Home == inputs.Paths.Home || previous.WorkingDir == inputs.WorkingDir) {
			t.Fatal("invocations shared inputs")
		}
		previous = inputs
	}
}

func TestProcessInputsEnvironmentPresence(t *testing.T) {
	for _, value := range []string{"", "relative", "invalid\nvalue", "value"} {
		t.Setenv("WEFT_TASK_TOKEN", value)
		inputs := CaptureProcess()
		t.Setenv("WEFT_TASK_TOKEN", "later")
		got, present := inputs.LookupEnv("WEFT_TASK_TOKEN")
		if !present || got != value {
			t.Fatalf("lost captured presence/value: %q %v", got, present)
		}
		copied := inputs.Environ()
		for n := range copied {
			copied[n] = "changed"
		}
		if got, _ := inputs.LookupEnv("WEFT_TASK_TOKEN"); got != value {
			t.Fatal("environment aliases caller")
		}
	}
	t.Setenv("WEFT_TASK_TOKEN", "")
	if err := os.Unsetenv("WEFT_TASK_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if _, present := CaptureProcess().LookupEnv("WEFT_TASK_TOKEN"); present {
		t.Fatal("unset token became present")
	}
}
