package cliartifact

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestScopeResolutionIgnoresCallerCancellation(t *testing.T) {
	scope, err := newGoCommandScope(os.Environ(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	scope.resolve(ctx)
	scope.resolve(t.Context())
	if scope.err != nil {
		t.Fatalf("live caller inherited resolution failure: %v", scope.err)
	}
	if err := scope.real.validate(); err != nil {
		t.Fatal(err)
	}
	if err := scope.program.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactJoinedFileFlags(t *testing.T) {
	for _, flag := range []string{"-modfile", "--modfile", "-overlay", "--overlay"} {
		for _, joined := range []bool{false, true} {
			name := flag
			if joined {
				name += "=value"
			}
			t.Run(name, func(t *testing.T) {
				root, err := os.OpenRoot(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = root.Close() }()
				flags := []string{flag, filepath.Join(root.Name(), "input.mod")}
				if joined {
					flags = []string{flag + "=" + flags[1]}
				}
				if err := root.WriteFile("input.mod", []byte("first"), 0600); err != nil {
					t.Fatal(err)
				}
				before := artifactKeyEnvironment("./cmd/weft", flags, nil, nil, nil)
				if err := root.WriteFile("input.mod", []byte("second"), 0600); err != nil {
					t.Fatal(err)
				}
				after := artifactKeyEnvironment("./cmd/weft", flags, nil, nil, nil)
				if before == after {
					t.Fatal("file bytes did not change artifact key")
				}
			})
		}
	}
}

func TestGoProbeUsesSuppliedRecursion(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sha, err := fileDigest(self)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(goRecursionEnv, sha+":8")
	for _, tc := range []struct{ marker, want string }{{sha + ":2", sha + ":3"}, {"", sha + ":1"}} {
		env, err := goProbeEnvironment([]string{goRecursionEnv + "=" + tc.marker})
		if err != nil {
			t.Fatal(err)
		}
		if got := environmentValue(env, goRecursionEnv); got != tc.want {
			t.Errorf("recursion marker = %q, want %q", got, tc.want)
		}
	}
}
