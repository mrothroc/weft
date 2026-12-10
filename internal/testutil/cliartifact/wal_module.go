package cliartifact

import (
	"path/filepath"

	"golang.org/x/mod/modfile"
)

// WALModuleManifest carries the checkout's replacements into the private WAL
// modfile. Go requires GOWORK=off when the fixture selects that modfile to
// substitute SQLite.
func WALModuleManifest(repo string, raw []byte) ([]byte, error) {
	path := filepath.Join(repo, "go.work")
	workspace, err := readSelectedInput(path)
	if err != nil {
		return nil, err
	}
	work, err := modfile.ParseWork(path, workspace, nil)
	if err != nil {
		return nil, err
	}
	module, err := modfile.Parse("go.mod", raw, nil)
	if err != nil {
		return nil, err
	}
	for _, r := range work.Replace {
		target := r.New.Path
		if r.New.Version == "" && !filepath.IsAbs(target) {
			target = filepath.ToSlash(filepath.Join(repo, target))
		}
		if err := module.AddReplace(r.Old.Path, r.Old.Version, target, r.New.Version); err != nil {
			return nil, err
		}
	}
	return module.Format()
}
