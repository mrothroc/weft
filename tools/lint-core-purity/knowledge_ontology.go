package main

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
)

var forbiddenKnowledgeOntologyTags = map[string]string{
	"ticket_status":  "domain ontology tag; plugin-owned knowledge schemas must define it outside core",
	"sprint_id":      "domain ontology tag; plugin-owned knowledge schemas must define it outside core",
	"release_id":     "domain ontology tag; plugin-owned knowledge schemas must define it outside core",
	"task_id":        "domain ontology tag; plugin-owned knowledge schemas must define it outside core",
	"project_id":     "domain ontology tag; plugin-owned knowledge schemas must define it outside core",
	"review_verdict": "review verdict tag; provider or domain plugin owns review outcome vocabulary",
}

var forbiddenKnowledgeOntologyTerms = map[string]string{
	"ticket_status":  "domain ontology vocabulary belongs to the plugin that owns that domain",
	"sprint_id":      "domain ontology vocabulary belongs to the plugin that owns that domain",
	"release_id":     "domain ontology vocabulary belongs to the plugin that owns that domain",
	"task_id":        "domain ontology vocabulary belongs to the plugin that owns that domain",
	"project_id":     "domain ontology vocabulary belongs to the plugin that owns that domain",
	"review_verdict": "review verdict vocabulary belongs to the plugin or provider that owns review outcomes",
}

func isKnowledgeSurfaceFile(path string) bool {
	slash := filepath.ToSlash(path)
	base := filepath.Base(slash)
	return strings.Contains(base, "knowledge") || strings.HasPrefix(base, "kb_")
}

func checkKnowledgeOntologyJSONTags(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	if !isKnowledgeSurfaceFile(path) {
		return nil
	}
	return checkJSONTagsAgainst(fset, f, path, allowed, forbiddenKnowledgeOntologyTags, "forbidden-knowledge-ontology-tag")
}

func checkKnowledgeOntologyIdentifiers(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	if !isKnowledgeSurfaceFile(path) {
		return nil
	}
	var out []violation
	check := func(id *ast.Ident) {
		if id == nil || id.Name == "_" {
			return
		}
		pos := fset.Position(id.Pos())
		if allowed[pos.Line] {
			return
		}
		if term, reason, ok := forbiddenKnowledgeOntologyTerm(id.Name); ok {
			out = append(out, violation{
				file:    path,
				line:    pos.Line,
				kind:    "forbidden-knowledge-ontology-identifier",
				name:    term,
				message: reason,
			})
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Field:
			for _, name := range x.Names {
				check(name)
			}
		case *ast.TypeSpec:
			check(x.Name)
		case *ast.ValueSpec:
			for _, name := range x.Names {
				check(name)
			}
		case *ast.FuncDecl:
			check(x.Name)
		}
		return true
	})
	return out
}

func checkKnowledgeOntologyStrings(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	if !isKnowledgeSurfaceFile(path) {
		return nil
	}
	var out []violation
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		pos := fset.Position(lit.Pos())
		if allowed[pos.Line] {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil || strings.Contains(value, "json:") {
			return true
		}
		if term, reason, ok := forbiddenKnowledgeOntologyTerm(value); ok {
			out = append(out, violation{
				file:    path,
				line:    pos.Line,
				kind:    "forbidden-knowledge-ontology-string",
				name:    term,
				message: reason,
			})
		}
		return true
	})
	return out
}

func checkKnowledgeOntologyComments(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	if !isKnowledgeSurfaceFile(path) {
		return nil
	}
	var out []violation
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			pos := fset.Position(c.Pos())
			if allowed[pos.Line] {
				continue
			}
			if term, reason, ok := forbiddenKnowledgeOntologyTerm(c.Text); ok {
				out = append(out, violation{
					file:    path,
					line:    pos.Line,
					kind:    "forbidden-knowledge-ontology-comment",
					name:    term,
					message: reason,
				})
			}
		}
	}
	return out
}

func forbiddenKnowledgeOntologyTerm(text string) (string, string, bool) {
	return forbiddenTerm(text, forbiddenKnowledgeOntologyTerms, true)
}
