// Package workspacefixture prepares disposable copies of the Weft Go workspace.
package workspacefixture

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/mod/modfile"
)

// Copy copies the root module metadata and nested workspace members from source
// into a private fixture directory. The caller selects the root package sources
// needed by its fixture.
func Copy(source, fixture string) (err error) {
	repo, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, repo.Close()) }()
	dest, err := os.OpenRoot(fixture)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dest.Close()) }()

	raw, err := repo.ReadFile("go.work")
	if err != nil {
		return err
	}
	work, err := modfile.ParseWork("go.work", raw, nil)
	if err != nil {
		return err
	}
	for _, use := range work.Use {
		name := filepath.Clean(use.Path)
		if name == "." {
			continue
		}
		if !filepath.IsLocal(name) {
			return fmt.Errorf("workspace member %q is outside the fixture", use.Path)
		}
		if err := copyMember(repo, dest.Name(), name); err != nil {
			return fmt.Errorf("copy workspace member %s: %w", name, err)
		}
	}
	for _, name := range []string{"go.work", "go.work.sum", "go.mod", "go.sum"} {
		data, err := repo.ReadFile(name)
		if err != nil {
			return err
		}
		if err := dest.WriteFile(name, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func copyMember(repo *os.Root, fixture, name string) (err error) {
	member, err := repo.OpenRoot(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, member.Close()) }()
	return os.CopyFS(filepath.Join(fixture, name), member.FS())
}
