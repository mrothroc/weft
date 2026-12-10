package main

import (
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/tools/internal/lintwalk"
)

// Direct function declarations and literal recording scripts are covered; this
// does not follow computed shell programs or arbitrary Go data flow.
func nativeCaptureViolations(corpus fs.FS) ([]string, error) {
	const owner = "internal/testutil/nativecapture/capture.go"
	var problems []string
	owners := map[string]int{}
	recorderBodies := 0
	err := fs.WalkDir(corpus, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name != "." {
				if lintwalk.SkipDir(entry.Name()) && entry.Name() != "testdata" {
					return fs.SkipDir
				}
				if _, err := fs.Stat(corpus, path.Join(name, "go.mod")); err == nil {
					return fs.SkipDir
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		data, err := fs.ReadFile(corpus, name)
		if err != nil {
			return err
		}
		var scan scanner.Scanner
		file := token.NewFileSet().AddFile(name, -1, len(data))
		scan.Init(file, data, nil, 0)
		previous := token.ILLEGAL
		for {
			_, tok, literal := scan.Scan()
			if tok == token.EOF {
				break
			}
			if previous == token.FUNC && tok == token.IDENT {
				switch literal {
				case "NewNativeCapture", "NewNamedNativeCapture", "newNativeCapture":
					if name != owner {
						problems = append(problems, "second native-capture recorder: "+name)
					} else {
						owners[literal]++
					}
				}
			}
			if tok == token.STRING {
				value, err := strconv.Unquote(literal)
				if err != nil {
					return err
				}
				recorder := strings.Contains(value, "printf "+"'%s\\000'") && strings.Contains(string(data), "CaptureManagedGit")
				if name == owner {
					if recorder {
						recorderBodies++
					}
					previous = tok
					continue
				}
				snapshot := strings.Contains(value, "git rev-parse "+"--path-format=absolute --git-dir --git-common-dir --show-toplevel --symbolic-full-name HEAD")
				if recorder || snapshot {
					problems = append(problems, "duplicate native/Git capture script: "+name)
				}
			}
			previous = tok
		}
		if name == owner && strings.Count(string(data), "gitfixture.CaptureManagedGit") != 1 {
			problems = append(problems, "native recorder must delegate managed-Git snapshot")
		}
		return nil
	})
	if recorderBodies != 1 {
		problems = append(problems, fmt.Sprintf("native recorder body count=%d", recorderBodies))
	}
	for _, function := range []string{"NewNativeCapture", "NewNamedNativeCapture", "newNativeCapture"} {
		if owners[function] != 1 {
			problems = append(problems, fmt.Sprintf("native-capture owner %s count=%d", function, owners[function]))
		}
	}
	return problems, err
}

func TestNativeCaptureConsumersShareHelper(t *testing.T) {
	checkNativeCaptureConsumersShareHelper(t, os.DirFS("../.."))
}
func checkNativeCaptureConsumersShareHelper(t *testing.T, corpus fs.FS) {
	t.Helper()
	problems, err := nativeCaptureViolations(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}
