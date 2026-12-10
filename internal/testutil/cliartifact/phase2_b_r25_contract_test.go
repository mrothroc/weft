//go:build unix

package cliartifact

import (
	"encoding/json"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/execproc"
)

func init() {
	bR25ContractCases = []deltaProcessCase{{"r25_contracts", testBR25Contracts}, {"r25_fix", testBR25Fix}, {"r25_lifecycle", testBR25Lifecycle}, {"r25_overlay_composition", testBR25OverlayComposition}, {"r26_private_parent", testBR26PrivateParent}}
}

func testBR25Contracts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	path := filepath.Join(root, "overlay.json")
	guard := bGuardBytes("processtest", "pool", "nonce")
	overlay := map[string][]byte{filepath.Join(root, "internal/cli/processtest/p2_b_owner_test.go"): []byte(bMergedOwnerProbe), filepath.Join(root, "internal/cli/processtest/p2_b_guard_test.go"): guard}
	args := bR25Args(path)
	t.Run("route_overlay", func(t *testing.T) {
		if err := bR25CheckRecipe(root, args, overlay, guard); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"argv", "overlay", "collision"} {
			t.Run(name, func(t *testing.T) {
				bad := map[string][]byte{}
				for k, v := range overlay {
					bad[k] = v
				}
				argv := append([]string(nil), args...)
				switch name {
				case "argv":
					argv[4] = "-json=false"
				case "overlay":
					delete(bad, filepath.Join(root, "internal/cli/processtest/p2_b_owner_test.go"))
				case "collision":
					bad[filepath.Join(root, "internal/testutil/cliartifact/build_context.go")] = []byte("collision")
				}
				if err := bR25CheckRecipe(root, argv, bad, guard); err == nil {
					t.Fatal("unlisted recipe admitted")
				} else {
					t.Log("WATCHED", err)
				}
			})
		}
	})
	t.Run("launcher", func(t *testing.T) {
		owner := filepath.Join(root, "go")
		raw := bR25LauncherSource(owner, "digest", []byte("record"), args)
		if bytesDigest(bR25LauncherSource("/owned/go", "sha", []byte("binding"), bR25Args("/owned/overlay.json"))) != "7f9cc2906cad9bdaf59fd4132f3234b499347f20776cb229261f04620770d07d" {
			t.Fatal("r25_refused: launcher minimality changed")
		}
		if err := bR25CheckLauncher(raw, owner, "digest", []byte("record"), args); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"exec.Command(", "LookPath(", "Setenv(", "flag.Parse(", "CaptureBuildContext("} {
			bad := append(append([]byte(nil), raw...), []byte(text)...)
			if err := bR25CheckLauncher(bad, owner, "digest", []byte("record"), args); err == nil {
				t.Fatal("launcher addition admitted", text)
			} else {
				t.Log("WATCHED", err)
			}
		}
	})
	t.Run("once_bytes", func(t *testing.T) {
		raw, err := os.ReadFile(RepositoryPath("internal/testutil/cliartifact/phase2_b_r25_events_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "once.go", raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "bR25Claim" {
				found = true
				body := string(raw[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset])
				left, e1 := format.Source([]byte("package x\n" + body))
				right, e2 := format.Source([]byte("package x\n" + bR25OnceDeclaration))
				if e1 != nil || e2 != nil || string(left) != string(right) {
					t.Fatal("once fixture differs from executable control")
				}
			}
		}
		if !found {
			t.Fatal("missing once producer")
		}
	})
	t.Run("post_install", func(t *testing.T) {
		for _, s := range []string{`if owner&&scenario!="r25_necessity"{R25ProbePoisonAfterOwnerInstall(t)}`, "func R25ProbePoisonAfterOwnerInstall", "bR25Claim(&r25Entered)", "r25_poison_after_install", "os.Setenv(\"PATH\"", "r25_necessity", "R25_OVERLAY_PROOF"} {
			if !strings.Contains(bMergedOwnerProbe, s) {
				t.Fatal("missing pinned post-install step", s)
			}
		}
	})
	t.Run("overlay_receipt", func(t *testing.T) {
		i := EffectiveDriverInputs{Overlay: map[string]string{"probe": "sha", "guard": "sha2"}}
		r := struct {
			RecipeSHA string
			Inputs    EffectiveDriverInputs
			Recipe    struct{ Effective *EffectiveDriverInputs }
		}{RecipeSHA: "recipe", Inputs: i}
		r.Recipe.Effective = &i
		raw, _ := json.Marshal(r)
		if err := bR25OverlayReceipt(raw, i.Overlay); err != nil {
			t.Fatal(err)
		}
		if err := bR25OverlayReceipt(raw, map[string]string{"probe": "wrong"}); err == nil {
			t.Fatal("lost overlay admitted")
		} else {
			t.Log("WATCHED", err)
		}
	})
	t.Run("ordering_receipt", func(t *testing.T) {
		raw := json.RawMessage(`{"Name":"r25_poison_after_install","Before":"/owned","After":"/poison","BindingCleared":true}`)
		r := bR25Receipt{Owner: "/owned/go", Poison: "/poison", Ordering: []json.RawMessage{raw}}
		if err := bR25VerifyOrdering(r); err != nil {
			t.Fatal(err)
		}
		r.Poison = "/different"
		if err := bR25VerifyOrdering(r); err == nil {
			t.Fatal("ordering mismatch admitted")
		} else {
			t.Log("WATCHED", err)
		}
	})

	t.Run("drain", func(t *testing.T) {
		good := execproc.ProcessEvidence{Joined: true, DrainKnown: true, Leader: execproc.ProcessIdentity{Birth: "birth"}}
		if err := bR25CheckDrain(&good, true, true); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"missing", "uncertain", "unjoined", "no_identity", "no_kill", "unreaped"} {
			t.Run(name, func(t *testing.T) {
				bad := good
				row := &bad
				killed, reaped := true, true
				switch name {
				case "missing":
					row = nil
				case "uncertain":
					bad.DrainKnown = false
				case "unjoined":
					bad.Joined = false
				case "no_identity":
					bad.Leader.Birth = ""
				case "no_kill":
					killed = false
				case "unreaped":
					reaped = false
				}
				if err := bR25CheckDrain(row, killed, reaped); err == nil {
					t.Fatal("accepted unproven drain", name)
				} else {
					t.Log("WATCHED", err)
				}
			})
		}
	})

}
