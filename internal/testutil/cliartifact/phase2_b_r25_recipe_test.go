//go:build unix

package cliartifact

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

func bR25OwnerCase(name string) bool {
	return name == "B001" || name == "B005" || name == "B008" || strings.HasPrefix(name, "r25_")
}
func bR25Args(overlay string) []string {
	return []string{"test", "-count=1", "-p=1", "-parallel=1", "-json", "-v", "-timeout=170s", "-run=^" + bR25Root + "$", "-overlay=" + overlay, "./internal/cli/processtest"}
}
func bR25CheckRecipe(root string, args []string, overlay map[string][]byte, guard []byte) error {
	path := selectedDriverFlag(args, "overlay")
	if !filepath.IsAbs(path) || !reflect.DeepEqual(args, bR25Args(path)) {
		return bRefusal("r25 route argv")
	}
	prefix := filepath.Join(root, "internal/cli/processtest")
	if len(overlay) != 2 || string(overlay[filepath.Join(prefix, "p2_b_owner_test.go")]) != bMergedOwnerProbe || string(overlay[filepath.Join(prefix, "p2_b_guard_test.go")]) != string(guard) {
		return bRefusal("r25 overlay keys or bytes")
	}
	return nil
}

// Fixed verification and exec only; the independent entry init is another file.
func bR25LauncherSource(owner, sha string, binding []byte, args []string) []byte {
	argv := []string{strconv.Quote(owner)}
	for _, arg := range args {
		argv = append(argv, strconv.Quote(arg))
	}
	return []byte(fmt.Sprintf(`package main
import("bytes";"crypto/sha256";"fmt";"os";"syscall")
func main(){
 root,err:=os.OpenRoot(%q);if err!=nil{panic(err)};defer root.Close()
 info,err:=root.Stat(".");if err!=nil||info.Mode().Perm()!=0700{panic("r25_refused: owner directory")}
 raw,err:=root.ReadFile(%q);if err!=nil||fmt.Sprintf("%%x",sha256.Sum256(raw))!=%q{panic("r25_refused: owner digest")}
 record,err:=root.ReadFile("go-owner.json");if err!=nil||!bytes.Equal(record,[]byte(%q)){panic("r25_refused: owner binding")}
 if err:=syscall.Exec(%q,[]string{%s},os.Environ());err!=nil{panic(err)}
}
`, filepath.Dir(owner), filepath.Base(owner), sha, string(binding), owner, strings.Join(argv, ",")))
}
func bR25CheckLauncher(raw []byte, owner, sha string, binding []byte, args []string) error {
	if string(raw) != string(bR25LauncherSource(owner, sha, binding, args)) {
		return bRefusal("r25 launcher bytes")
	}
	return nil
}
func bR25LaunchEnvironment(base []string, scenario, poison, goroot, temp string) []string {
	env := append([]string(nil), base...)
	for _, key := range []string{contextEnv, "GO_WEFT_CLI_COMPILE_REPLAY", recipeEnv, goRecursionEnv} {
		env = removeEnvironmentValue(env, key)
	}
	env = replaceEnv(env, "GO_WEFT_P2_OWNER_CASE", scenario)
	env = replaceEnv(env, "GO_WEFT_P2_POISON_DIR", poison)
	env = replaceEnv(env, "GO_WEFT_P2_REAL_GOROOT", goroot)
	return replaceEnv(env, "TMPDIR", temp)
}
func removeEnvironmentValue(env []string, key string) []string {
	result := []string{}
	for _, v := range env {
		if !strings.HasPrefix(v, key+"=") {
			result = append(result, v)
		}
	}
	return result
}

func bR25OverlayReceipt(raw []byte, expected map[string]string) error {
	var receipt struct {
		RecipeSHA string
		Inputs    EffectiveDriverInputs
		Recipe    struct{ Effective *EffectiveDriverInputs }
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return err
	}
	if receipt.RecipeSHA == "" || receipt.Recipe.Effective == nil {
		return bRefusal("r25 missing compile receipt")
	}
	for key, digest := range expected {
		if receipt.Inputs.Overlay[key] != digest || receipt.Recipe.Effective.Overlay[key] != digest {
			return bRefusal("r25 lost inherited overlay")
		}
	}
	if err := verifyEffectiveDriverInputs(receipt.Inputs, *receipt.Recipe.Effective); err != nil {
		return err
	}
	return nil
}

func bR25VerifyOrdering(r bR25Receipt) error {
	if len(r.Ordering) != 1 {
		return bRefusal("r25 missing ordering receipt")
	}
	var order struct {
		Name, Before, After, First, GOROOT string
		BindingCleared                     bool
	}
	if err := json.Unmarshal(r.Ordering[0], &order); err != nil {
		return err
	}
	if r.Case == "r25_necessity" {
		if order.Name != "r25_necessity_shim" || order.First != filepath.Dir(r.Owner) || order.GOROOT != r.GOROOT {
			return bRefusal("r25 necessity did not select installed shim")
		}
	} else if order.Name != "r25_poison_after_install" || order.Before != filepath.Dir(r.Owner) || order.After != r.Poison || !order.BindingCleared {
		return bRefusal("r25 poison ordering mismatch")
	}
	return nil
}
