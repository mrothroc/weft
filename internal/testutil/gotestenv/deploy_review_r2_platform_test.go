package gotestenv

import (
	"os"
	"os/exec"
	"slices"
	"testing"
)

func TestNoTelemetryEnvironmentPlatformRules(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"windows", "linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			home := t.TempDir()
			for _, owned := range []bool{false, true} {
				name := "ambient"
				ownedHome := ""
				if owned {
					name, ownedHome = "owned", home
				}
				t.Run(name, func(t *testing.T) {
					env := []string{"HOME=" + home, "hOmE=" + home, "go_Telemetry_CHILD=0", "xdg_CONFIG_home=foreign", "AppData=foreign", "test_TELEMETRY_dir=foreign", "OTHER=kept"}
					got := noTelemetryForOS(t, env, ownedHome, goos, func(...string) *exec.Cmd { return exec.Command(self, "-test.run=^$") })
					for _, entry := range env[2:6] {
						want := goos != "windows" || !owned && entry != env[2]
						if slices.Contains(got, entry) != want {
							t.Errorf("entry %q retained = %v, want %v", entry, slices.Contains(got, entry), want)
						}
					}
					if !slices.Contains(got, "OTHER=kept") {
						t.Error("unrelated environment changed")
					}
				})
			}
		})
	}
	// Only the mixed-case HOME is supplied here, exercising recognition directly.
	home := t.TempDir()
	_ = noTelemetryForOS(t, []string{"hOmE=" + home}, home, "windows", func(...string) *exec.Cmd { return exec.Command(self, "-test.run=^$") })
}
