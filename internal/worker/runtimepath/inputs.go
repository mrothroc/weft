package runtimepath

import (
	"context"
	"fmt"
	"os"
)

// Inputs holds invocation-owned path settings. Resolving a setting still performs
// the owner's filesystem checks at the point of use; capture has no file effects.
type Inputs struct {
	RuntimeDir   string
	AuthorityDir string
	Home         string
	HomeErr      error
	TempDir      string
	Environment  []string
}

// Capture is the process-environment adapter for composition roots. Consumers
// below a root receive Inputs rather than calling this adapter again.
func Capture() Inputs {
	home, err := os.UserHomeDir()
	return Inputs{RuntimeDir: os.Getenv(Env), AuthorityDir: os.Getenv(AuthorityEnv), Home: home, HomeErr: err, TempDir: os.TempDir(), Environment: os.Environ()}
}

func (i Inputs) Layout() (Layout, error) {
	if i.RuntimeDir == "" && i.HomeErr != nil {
		return Layout{}, fmt.Errorf("resolve worker runtime HOME: %w", i.HomeErr)
	}
	return Resolve(i.RuntimeDir, i.Home)
}

func (i Inputs) AuthorityRoot() (string, error)          { return resolveAuthorityRoot(i, true, false) }
func (i Inputs) ExistingAuthorityRoot() (string, error)  { return resolveAuthorityRoot(i, false, false) }
func (i Inputs) CandidateAuthorityRoot() (string, error) { return resolveAuthorityRoot(i, false, true) }

func (i Inputs) ResolveForProject(ctx context.Context, project string) (Layout, error) {
	layout, err := i.Layout()
	if err != nil || !layout.Overridden {
		return layout, err
	}
	return resolveLayoutForProject(ctx, layout, project, i.Environment)
}
