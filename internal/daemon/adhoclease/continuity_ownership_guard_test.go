package adhoclease

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// Primitive implementations have a closed internal dependency graph, not a
// filename-wide exemption. No live API/gate/writer is an allowed entry point.
var continuityPrimitiveEdges = map[string]map[string]bool{
	"continuity_unix.go:lockContinuity":         {"lockContinuityMode": true},
	"continuity_unix.go:lockExistingContinuity": {"lockContinuityMode": true},
	"continuity.go:(*Continuity).load":          {"checkIdentity": true},
	"continuity.go:(*Continuity).save":          {"checkIdentity": true},
	"continuity.go:(*Continuity).readDB":        {"readContinuityHead": true},
	"continuity.go:(*Continuity).recover":       {"verifyAttachmentProvenance": true, "load": true, "readDB": true, "save": true},
	"issuer_context.go:verifyCommittedIssuer":   {"verifyAttachmentProvenance": true, "load": true, "readContinuityHead": true},
}

func continuityPrimitiveReference(expr ast.Expr) string {
	var name string
	switch value := expr.(type) {
	case *ast.Ident:
		name = value.Name
	case *ast.SelectorExpr:
		name = value.Sel.Name
	}
	switch name {
	case "lockContinuity", "lockExistingContinuity", "lockContinuityMode", "acquireContinuityLock", "continuityScope",
		"recover", "Check", "writeHeld", "writeTransition", "readDB", "readContinuityHead", "verifyCommittedIssuer", "verifyAttachmentProvenance", "checkIdentity", "load", "save":
		return name
	}
	return ""
}

func continuityDeclarationName(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	pointer := false
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver, pointer = star.X, true
	}
	if id, ok := receiver.(*ast.Ident); ok {
		if pointer {
			return "(*" + id.Name + ")." + fn.Name.Name
		}
		return "(" + id.Name + ")." + fn.Name.Name
	}
	return "unknown receiver." + fn.Name.Name
}

func continuityOwnershipViolations(sources map[string][]byte) []string {
	set := token.NewFileSet()
	var violations []string
	owners := 0
	for name, source := range sources {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, name, source, 0)
		if err != nil {
			violations = append(violations, err.Error())
			continue
		}
		for _, declaration := range file.Decls {
			owner := filepath.Base(name) + ":<initializer>"
			var body ast.Node = declaration
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				owner = filepath.Base(name) + ":" + continuityDeclarationName(fn)
				body = fn.Body
				if fn.Body == nil {
					continue
				}
			}
			boundary := owner == "continuity_validation.go:withContinuityValidation"
			if boundary {
				owners++
			}
			fail := func(node ast.Node, reason string) {
				violations = append(violations, fmt.Sprintf("%s: %s: %s", set.Position(node.Pos()), owner, reason))
			}
			ast.Inspect(body, func(node ast.Node) bool {
				switch value := node.(type) {
				case *ast.Ident:
					// Declaration/local names are not references. Fun references are
					// checked below using parser object identity or selector names.
					if value.Obj != nil && value.Obj.Kind == ast.Fun {
						if primitive := continuityPrimitiveReference(value); primitive != "" && !boundary && !continuityPrimitiveEdges[owner][primitive] {
							fail(value, "primitive reference outside continuity boundary: "+primitive)
						}
					}
				case *ast.SelectorExpr:
					if primitive := continuityPrimitiveReference(value); primitive != "" && !boundary && !continuityPrimitiveEdges[owner][primitive] {
						fail(value, "primitive reference outside continuity boundary: "+primitive)
					}
					if value.Sel.Name == "Flock" {
						backend := owner == "continuity_unix.go:lockContinuityMode" || owner == "continuity_unix.go:acquireContinuityLock" || owner == "gate_unix.go:(*Store).withGate"
						if !backend {
							fail(value, "native locking outside declared backends")
						}
					}
					if value.Sel.Name == "Store" || value.Sel.Name == "Add" {
						if field, ok := value.X.(*ast.SelectorExpr); ok {
							switch field.Sel.Name {
							case "quarantined", "continuityUnresolved", "validationEpoch":
								if !boundary {
									fail(value, "continuity publication outside boundary")
								}
							}
						}
					}
				case *ast.CompositeLit:
					if id, ok := value.Type.(*ast.Ident); ok && id.Name == "continuityScopeProof" && !boundary {
						fail(value, "held-scope proof constructed outside boundary")
					}
				}
				return true
			})
		}
		// Unresolved identifiers include cross-file function references. Inspect
		// them in the same owning declaration without relying on build tags or a
		// platform-specific go/types run.
		for _, declaration := range file.Decls {
			owner := filepath.Base(name) + ":<initializer>"
			var body ast.Node = declaration
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				owner = filepath.Base(name) + ":" + continuityDeclarationName(fn)
				if fn.Body == nil {
					continue
				}
				body = fn.Body
			}
			ast.Inspect(body, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok && id.Obj == nil {
					if primitive := continuityPrimitiveReference(id); primitive != "" && owner != "continuity_validation.go:withContinuityValidation" && !continuityPrimitiveEdges[owner][primitive] {
						violations = append(violations, fmt.Sprintf("%s: %s: primitive reference outside continuity boundary: %s", set.Position(id.Pos()), owner, primitive))
					}
				}
				return true
			})
		}
	}
	if owners != 1 {
		violations = append(violations, fmt.Sprintf("continuity boundary owners=%d, want exactly one", owners))
	}
	return violations
}

func continuityProductionSources() (map[string][]byte, error) {
	entries, err := os.ReadDir(".")
	if err != nil {
		return nil, err
	}
	sources := make(map[string][]byte)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		sources[name] = source
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("empty continuity source inventory")
	}
	return sources, nil
}
