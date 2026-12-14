// Package m0source reads the declarations and reviewed dispositions shared by
// the M0 table generator and the independent source inventory check.
package m0source

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type Input struct {
	Path string
	Data []byte
}
type Definition struct{ Path, Symbol, Platform, Digest, BodyDigest string }
type Disposition struct{ Path, Symbol, Platform, Digest, BodyDigest, Class, ProofRevision, ExclusionReason string }

const ReviewedPath = "internal/daemon/escalation/testdata/m0-source-reviewed.json"

// ReadInputs also returns skipped generated paths for the inventory guard.
func ReadInputs(root string) ([]Input, []string, error) {
	// The pre-push hook uses this same manifest. Entries ending in / describe
	// immediate non-test Go files. Other entries are hook inputs only.
	manifest, err := os.ReadFile(filepath.Join(root, "internal/daemon/escalation/testdata/m0-source-inputs.txt"))
	if err != nil {
		return nil, nil, err
	}
	directories := []string{}
	for _, line := range strings.Split(string(manifest), "\n") {
		if strings.HasSuffix(line, "/") {
			directories = append(directories, line)
		}
	}
	if len(directories) == 0 {
		return nil, nil, errors.New("M0 input manifest has no source directories")
	}
	var generated []string
	out := []Input{}
	for _, dir := range directories {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			path := filepath.ToSlash(filepath.Join(dir, entry.Name()))
			data, err := os.ReadFile(filepath.Join(root, path))
			if err != nil {
				return nil, nil, err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, data, parser.PackageClauseOnly|parser.ParseComments)
			if err != nil {
				return nil, nil, err
			}
			if ast.IsGenerated(file) {
				generated = append(generated, path)
				continue
			}
			out = append(out, Input{path, data})
		}
	}
	return out, generated, nil
}

var positionType = reflect.TypeFor[token.Pos]()

func canonicalAST(v reflect.Value) any {
	if !v.IsValid() {
		return nil
	}
	if v.Type() == positionType {
		return nil
	}
	if v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		return canonicalAST(v.Elem())
	}
	switch v.Kind() {
	case reflect.Struct:
		out := map[string]any{"@": v.Type().String()}
		for i := 0; i < v.NumField(); i++ {
			name := v.Type().Field(i).Name
			if name == "Obj" || name == "Scope" || name == "Unresolved" || name == "Doc" || name == "Comment" || name == "Comments" || v.Field(i).Type() == positionType {
				continue
			}
			out[name] = canonicalAST(v.Field(i))
		}
		return out
	case reflect.Slice:
		out := []any{}
		for i := 0; i < v.Len(); i++ {
			out = append(out, canonicalAST(v.Index(i)))
		}
		return out
	default:
		return v.Interface()
	}
}

// Derive fingerprints all platforms, including methods with canonical receiver identities.
func Derive(root string, inputs []Input) ([]Definition, error) {
	resolver := importResolver{root: root, names: make(map[string]string)}
	out := []Definition{}
	for _, input := range inputs {
		file, err := parser.ParseFile(token.NewFileSet(), input.Path, input.Data, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		if ast.IsGenerated(file) {
			continue
		}
		conditions := []string{}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if strings.HasPrefix(comment.Text, "//go:build ") {
					conditions = append(conditions, comment.Text)
				}
			}
		}
		platform := filepath.Base(input.Path) + ":" + strings.Join(conditions, ";")
		imports, err := resolver.resolve(file.Imports)
		if err != nil {
			return nil, fmt.Errorf("M0 imports in %s: %w", input.Path, err)
		}
		initIndex := 0
		duplicateSymbols := map[string]int{}
		add := func(symbol string, node ast.Node, selected []any) {
			if symbol == "_" || strings.Contains(symbol, "_,") {
				i := duplicateSymbols[symbol]
				duplicateSymbols[symbol] = i + 1
				symbol += "/" + strconv.Itoa(i)
			}
			canonical := canonicalAST(reflect.ValueOf(node))
			data, _ := json.Marshal([]any{file.Name.Name, selected, platform, canonical})
			body, _ := json.Marshal([]any{file.Name.Name, canonical})
			out = append(out, Definition{input.Path, symbol, platform, public.MaintenanceBytesDigest(data), public.MaintenanceBytesDigest(body)})
		}
		for _, decl := range file.Decls {
			switch node := decl.(type) {
			case *ast.FuncDecl:
				symbol := node.Name.Name
				if node.Recv != nil {
					data, _ := json.Marshal(canonicalAST(reflect.ValueOf(node.Recv.List[0].Type)))
					symbol = string(data) + "." + symbol
				}
				if symbol == "init" {
					symbol += "/" + strconv.Itoa(initIndex)
					initIndex++
				}
				add(symbol, node, imports.forNode(node))
			case *ast.GenDecl:
				if node.Tok == token.IMPORT {
					continue
				}
				var selected []any
				for _, spec := range node.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						add(spec.Name.Name, spec, imports.forNode(spec))
					case *ast.ValueSpec:
						names := []string{}
						for _, name := range spec.Names {
							names = append(names, name.Name)
						}
						// An omitted const expression repeats the preceding type
						// and expressions, including their package qualifiers.
						if node.Tok != token.CONST || len(spec.Values) != 0 {
							selected = imports.forNode(spec)
						}
						add(strings.Join(names, ","), spec, selected)
					}
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Definition) int { return strings.Compare(a.Path+":"+a.Symbol, b.Path+":"+b.Symbol) })
	return out, nil
}

// LoadReviewed rejects ambiguous review records before indexing by path and symbol.
func LoadReviewed(path string) ([]Disposition, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("m0 source reviewed: read failed: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("m0 source reviewed: empty file")
	}
	var records []json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err = decoder.Decode(&records); err != nil {
		return nil, fmt.Errorf("m0 source reviewed: malformed JSON: %w", err)
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("m0 source reviewed: trailing JSON")
	}
	if len(records) == 0 {
		return nil, errors.New("m0 source reviewed: empty set")
	}
	out := make([]Disposition, 0, len(records))
	identities := map[string]bool{}
	for _, raw := range records {
		fields := json.NewDecoder(bytes.NewReader(raw))
		opening, _ := fields.Token()
		if opening != json.Delim('{') {
			return nil, errors.New("m0 source reviewed: record is not an object")
		}
		seen := map[string]bool{}
		for fields.More() {
			token, _ := fields.Token()
			key := token.(string)
			if seen[key] {
				return nil, fmt.Errorf("m0 source reviewed: duplicate field %q", key)
			}
			seen[key] = true
			switch key {
			case "Path", "Symbol", "Platform", "Digest", "BodyDigest", "Class", "ProofRevision", "ExclusionReason":
			default:
				return nil, fmt.Errorf("m0 source reviewed: unknown field %q", key)
			}
			var value json.RawMessage
			if err = fields.Decode(&value); err != nil {
				return nil, fmt.Errorf("m0 source reviewed: malformed field: %w", err)
			}
		}
		var record Disposition
		strict := json.NewDecoder(bytes.NewReader(raw))
		strict.DisallowUnknownFields()
		if err = strict.Decode(&record); err != nil {
			return nil, fmt.Errorf("m0 source reviewed: invalid record: %w", err)
		}
		key := record.Path + ":" + record.Symbol
		if identities[key] {
			return nil, fmt.Errorf("m0 source reviewed: duplicate identity: %s", key)
		}
		identities[key] = true
		out = append(out, record)
	}
	return out, nil
}
