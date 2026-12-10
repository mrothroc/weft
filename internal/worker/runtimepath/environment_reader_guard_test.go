package runtimepath

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Exact pre-existing reader counts are a ratchet, not file exemptions. Remove
// entries as input capture moves these consumers to their owner.
var existingRuntimeReaders = map[string]int{
	"internal/plugin/bundled_cache.go#bundledCacheRoot#Getenv":                  1,
	"internal/plugin/bundled_cache.go#bundledDefaultCacheRoot#Getenv":           1,
	"internal/plugin/runtime_cache.go#validateBundledRuntimeDestination#Getenv": 1,
	"internal/plugin/runtime_cache.go#validateBundledRuntimeCache#Getenv":       1,
	"internal/plugin/runtime_cache.go#prepareBundledRuntimeCache#Getenv":        1,
	"internal/testutil/runtimeenv/runtimeenv.go#Run#Getenv":                     1,
	"tools/check-guarded-pi/helper.go#insideRun#Getenv":                         1,
}

func TestRuntimeEnvironmentReaderGuardControls(t *testing.T) {
	for _, body := range []string{
		`func f(){ _ = os.Getenv(runtimepath.Env) }`,
		`func f(){ _,_ = os.LookupEnv(runtimepath.Env) }`,
		`func f(){ _ = os.Getenv("WEFT_RUNTIME_DIR") }`,
		`func f(){ _,_ = os.LookupEnv("WEFT_RUNTIME_DIR") }`,
		`func f(){ key:=runtimepath.Env; get:=os.Getenv; _=get(key) }`,
	} {
		source := []byte("package p\nimport os \"os\"\nimport runtimepath \"wefthq.dev/weft/internal/worker/runtimepath\"\n" + body)
		findings, err := scanRuntimeSource("internal/cli/reader.go", source)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range findings {
			found = found || strings.Contains(f, "runtime selection read outside runtimepath")
		}
		if !found {
			t.Errorf("guard missed production environment read: %s; findings=%v", body, findings)
		}
	}
	source := []byte(`package p
 import env "os"
 import pool "wefthq.dev/weft/internal/worker/runtimepath"
 func f(){ _,_ = env.LookupEnv(pool.Env) }`)
	findings, err := scanRuntimeSource("internal/app/reader.go", source)
	if err != nil || len(findings) == 0 {
		t.Fatalf("import aliases bypassed reader guard: %v %v", findings, err)
	}
	for _, filename := range []string{"internal/worker/runtimepath/inputs.go", "internal/cli/reader_test.go"} {
		findings, err = scanRuntimeSource(filename, source)
		if err != nil || len(findings) != 0 {
			t.Fatalf("owner or fixture refused: %s %v %v", filename, findings, err)
		}
	}
	other := []byte(`package p;import "os";func f(){ _=os.Getenv("OTHER_SETTING") }`)
	findings, err = scanRuntimeSource("internal/app/reader.go", other)
	if err != nil || len(findings) != 0 {
		t.Fatalf("unrelated setting refused: %v %v", findings, err)
	}
}

func TestRuntimeEnvironmentReaderPinsAreNarrow(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source unavailable")
	}
	root, err := os.OpenRoot(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	filename := "internal/plugin/runtime_cache.go"
	source, err := root.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	controls := map[string]string{
		"unchanged": string(source),
		"extra-function": string(source) + `
func extraRuntimeReader(){ _ = os.Getenv(runtimepath.Env) }`,
		"extra-in-registered-function": strings.Replace(string(source), "func validateBundledRuntimeDestination(path string) error {", "func validateBundledRuntimeDestination(path string) error {\n _,_ = os.LookupEnv(runtimepath.Env)", 1),
		"extra-same-operation":         strings.Replace(string(source), "func validateBundledRuntimeDestination(path string) error {", "func validateBundledRuntimeDestination(path string) error {\n _ = os.Getenv(runtimepath.Env)", 1),
		"removed-reader":               strings.Replace(string(source), `if os.Getenv(runtimepath.Env) == "" {`, `if false {`, 1),
	}
	for name, input := range controls {
		t.Run(name, func(t *testing.T) {
			findings, err := scanRuntimeSource(filename, []byte(input))
			if err != nil {
				t.Fatal(err)
			}
			if (len(findings) == 0) != (name == "unchanged") {
				t.Fatalf("reader pin broadened: %v", findings)
			}
		})
	}
}
