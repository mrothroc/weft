package adhoclease

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// operationDecodeViolations reports hand-rolled payload decoding in production
// sources. Stored and wire payloads are read through the daemonproto closed
// decoders against a named declaration, so two constructs have no production
// use in this package: an encoding/json decode, which ignores unknown fields,
// and a variable of anonymous struct type, which is a private copy of a shape.
func operationDecodeViolations(sources map[string][]byte) []string {
	set := token.NewFileSet()
	var violations []string
	for name, source := range sources {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, name, source, 0)
		if err != nil {
			violations = append(violations, err.Error())
			continue
		}
		fail := func(node ast.Node, reason string) {
			violations = append(violations, fmt.Sprintf("%s: %s", set.Position(node.Pos()), reason))
		}
		jsonNames := map[string]bool{}
		for _, spec := range file.Imports {
			if path, _ := strconv.Unquote(spec.Path.Value); path != "encoding/json" {
				continue
			}
			local := "json"
			if spec.Name != nil {
				local = spec.Name.Name
			}
			if local == "." || local == "_" {
				fail(spec, "encoding/json must be imported under a name the decode guard can follow")
				continue
			}
			jsonNames[local] = true
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch value := node.(type) {
			case *ast.SelectorExpr:
				// Any reference counts, not only a call: a function value
				// decodes just as loosely.
				if id, ok := value.X.(*ast.Ident); ok && id.Obj == nil && jsonNames[id.Name] {
					switch value.Sel.Name {
					case "Unmarshal", "NewDecoder", "Decoder", "Unmarshaler":
						fail(value, "encoding/json "+value.Sel.Name+": decode a payload through daemonproto.DecodeClosed or its typed decoders")
					}
				}
			case *ast.ValueSpec:
				if _, anonymous := value.Type.(*ast.StructType); anonymous {
					fail(value, "variable of anonymous struct type: declare the payload shape once and decode into it")
				}
			}
			return true
		})
	}
	return violations
}

func TestOperationPayloadDecodeGuard(t *testing.T) {
	sources, err := continuityProductionSources()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sources["engine_failure_inspection.go"]; !ok {
		t.Fatal("source inventory does not include engine_failure_inspection.go")
	}
	if violations := operationDecodeViolations(sources); len(violations) != 0 {
		t.Fatalf("hand-rolled payload decode:\n%s", strings.Join(violations, "\n"))
	}
}

func TestOperationPayloadDecodeGuardDetectsHandRolledDecodes(t *testing.T) {
	const header = "package adhoclease\n"
	for name, c := range map[string]struct {
		source string
		want   int
	}{
		"closed decode into a named type": {header + `import "wefthq.dev/weft/core/plugin/daemonproto"
func f(raw []byte) error { var report failReport; return daemonproto.DecodeClosed(raw, &report) }`, 0},
		"marshal and raw message stay available": {header + `import "encoding/json"
func f(v any) (json.RawMessage, error) { return json.Marshal(struct{ A any }{v}) }`, 0},
		"plain unmarshal": {header + `import "encoding/json"
func f(raw []byte, out *failReport) error { return json.Unmarshal(raw, out) }`, 1},
		"aliased unmarshal": {header + `import stdjson "encoding/json"
func f(raw []byte, out *failReport) error { return stdjson.Unmarshal(raw, out) }`, 1},
		"unmarshal as a function value": {header + `import "encoding/json"
var decode = json.Unmarshal`, 1},
		"stream decoder": {header + `import ("bytes"; "encoding/json")
func f(raw []byte, out *failReport) error { return json.NewDecoder(bytes.NewReader(raw)).Decode(out) }`, 1},
		"dot import": {header + `import . "encoding/json"
func f(raw []byte, out *failReport) error { return Unmarshal(raw, out) }`, 1},
		"anonymous payload struct": {header + `import "wefthq.dev/weft/core/plugin/daemonproto"
func f(raw []byte) error { var failure struct { Reason string }; return daemonproto.DecodeClosed(raw, &failure) }`, 1},
		"anonymous struct and plain unmarshal": {header + `import "encoding/json"
func f(raw []byte) error { var failure struct { Reason string }; return json.Unmarshal(raw, &failure) }`, 2},
		"a local named json is not the package": {header + `func f(json interface{ Unmarshal() error }) error { return json.Unmarshal() }`, 0},
		"unparsable source":                     {header + `func f( {`, 1},
		"test files are outside the guard":      {"", 0},
	} {
		t.Run(name, func(t *testing.T) {
			file := "probe.go"
			if c.source == "" {
				file, c.source = "probe_test.go", header+`import "encoding/json"
func f(raw []byte, out *failReport) error { return json.Unmarshal(raw, out) }`
			}
			if got := operationDecodeViolations(map[string][]byte{file: []byte(c.source)}); len(got) != c.want {
				t.Fatalf("violations=%d, want %d: %v", len(got), c.want, got)
			}
		})
	}
}
