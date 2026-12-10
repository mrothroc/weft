package sqlite

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const leaseRootRuleOwner = "plugins/weft-local/internal/storage/lease_root.go"

func leaseRootRuleSourceGuard(sources map[string]string) error {
	definitions := map[string]int{"LeaseRootAdmits": 0, "LeaseRootAdmissionSQL": 0}
	sqlRule := regexp.MustCompile(`(?i)project_root\s*=\s*\?\s+OR\s+project_root\s*=\s*''`)
	goRule := regexp.MustCompile(`(?i)return\s+\w*root\w*\s*==\s*""\s*\|\|\s*\w*root\w*\s*==\s*""\s*\|\|`)
	for path, source := range sources {
		for name := range definitions {
			count := len(regexp.MustCompile(`func\s+`+name+`\s*\(`).FindAllString(source, -1))
			definitions[name] += count
			if count != 0 && path != leaseRootRuleOwner {
				return fmt.Errorf("second root rule owner in %s", path)
			}
		}
		if path != leaseRootRuleOwner && (sqlRule.MatchString(source) || goRule.MatchString(source)) {
			return fmt.Errorf("second root rule copy in %s", path)
		}
	}
	for name, count := range definitions {
		if count != 1 {
			return fmt.Errorf("root rule %s has %d definitions", name, count)
		}
	}
	return nil
}
func TestLeaseRootRuleSingleOwnerAcrossRepository(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := checkout.Close(); err != nil {
			t.Error(err)
		}
	})
	sources := map[string]string{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "scratch" || d.Name() == "vendor" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file, err := checkout.Open(rel)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(file)
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		sources[filepath.ToSlash(rel)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := leaseRootRuleSourceGuard(sources); err != nil {
		t.Fatal(err)
	}
	sources["copied.go"] = "package copied;func shadowRoot(root string)(string,[]any){ return `(project_root=? OR project_root='')`,[]any{root} }"
	if err := leaseRootRuleSourceGuard(sources); err == nil {
		t.Fatal("root guard missed second root rule")
	}
}
