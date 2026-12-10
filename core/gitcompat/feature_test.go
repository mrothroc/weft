package gitcompat

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfake"
)

// A feature question is answered from the compatibility probe's own verdict:
// it starts no process of its own, cached or not.
func TestSupportsSharesTheVersionProbe(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{"2.36.0", false}, {"2.49.9", false}, {"2.50.0", true}, {"2.54.0 (Apple Git-157)", true}, {"3.0.0", true},
	} {
		t.Run(tc.version, func(t *testing.T) {
			g := gitfake.New(t, gitfake.Version(tc.version), "exit 0")
			for range 3 {
				got, err := Supports(t.Context(), g.Path, "", nil, FsckReferencesSwitchVersion)
				if err != nil || got != tc.want {
					t.Fatalf("Supports = %v, %v; want %v", got, err, tc.want)
				}
			}
			if err := Check(t.Context(), g.Path, "", nil); err != nil {
				t.Fatal(err)
			}
			if got := g.Args(t); len(got) != 1 || got[0] != "--version" {
				t.Fatalf("probes %v", got)
			}
		})
	}
}

// A refused or unidentified Git supports nothing, and reports its refusal.
func TestSupportsRefusesWithTheCheck(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.35.0"), "exit 0")
	if got, err := Supports(t.Context(), g.Path, "", nil, FsckReferencesSwitchVersion); got || err == nil {
		t.Fatalf("Supports = %v, %v", got, err)
	}
	if got, err := Supports(t.Context(), gitfake.Unavailable(t, "absent").Path, "", nil, FsckReferencesSwitchVersion); got || err != nil {
		t.Fatalf("unavailable Git: Supports = %v, %v", got, err)
	}
}

func TestSupportsPreservesProbeDiagnosticAcrossCache(t *testing.T) {
	g := gitfake.New(t, "printf 'probe-causal-marker\\n' >&2; exit 23", "exit 0")
	ctx := WithCacheDiagnosticSanitizer(t.Context(), func(text string) string { return text })
	for range 2 {
		supported, err := Supports(ctx, g.Path, "", nil, FsckReferencesSwitchVersion)
		var facts *DiagnosticError
		var requirement *RequirementError
		if supported || !errors.As(err, &facts) || !errors.As(err, &requirement) || requirement.Reason != "version_probe_failed" || err.Error() != requirement.Error() || facts.Subcommand != "--version" || facts.ArgvClass != "compatibility_probe" || facts.Status != "exited" || facts.ExitCode == nil || *facts.ExitCode != 23 || !facts.StderrComplete || facts.Stderr != "probe-causal-marker\n" {
			t.Fatalf("feature refusal lost probe facts: supported=%t err=%v facts=%#v", supported, err, facts)
		}
	}
	if got := g.Args(t); len(got) != 1 || got[0] != "--version" {
		t.Fatalf("extra probe: %v", got)
	}
}

func TestSupportsVanishedExecutableIsUnknown(t *testing.T) {
	g := gitfake.New(t, "printf 'git version 2.50.0\\n'; rm -- \"$0\"", "exit 0")
	if supported, err := Supports(t.Context(), g.Path, "", nil, FsckReferencesSwitchVersion); supported || err != nil {
		t.Fatalf("vanished executable supports a feature: supported=%t err=%v", supported, err)
	}
}
