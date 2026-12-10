package cliartifact

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

const recipeEnv = "GO_WEFT_CLI_RECIPE_FILE"

type compileReceipt struct {
	ProgramSHA, Directory, EnvironmentSHA, ExecutableSHA string
	Args                                                 []string
	Effective                                            *EffectiveDriverInputs `json:",omitempty"`
}

type verifiedDriver struct {
	Recipe                              compileReceipt
	ContextDigest, SourceSHA, RecipeSHA string
	Attestation                         DriverAttestation
	Inputs                              EffectiveDriverInputs
	DeltaAttestation                    driverDeltaAttestation
	ReceiptPath                         string
}

func bytesDigest(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }
func environmentDigest(environment []string) string {
	raw, _ := json.Marshal(compilerEnvironmentKey(environment))
	return bytesDigest(raw)
}

// This runs in the Go argv owner, after that exact command succeeds. No raw
// environment (which may contain credentials) is written into the receipt.
func recordCompile(path, program, cwd string, environment, args []string) error {
	output := ""
	for i, arg := range args {
		if arg == "-o" && i+1 < len(args) {
			output = args[i+1]
		}
		if strings.HasPrefix(arg, "-o=") {
			output = strings.TrimPrefix(arg, "-o=")
		}
	}
	if output == "" {
		return unsupported("driver compiler did not name an output")
	}
	if !filepath.IsAbs(output) {
		output = filepath.Join(cwd, output)
	}
	programSHA, err := fileDigest(program)
	if err != nil {
		return err
	}
	executableSHA, err := fileDigest(output)
	if err != nil {
		return err
	}
	receipt := compileReceipt{ProgramSHA: programSHA, Directory: cwd, EnvironmentSHA: environmentDigest(environment), ExecutableSHA: executableSHA, Args: append([]string(nil), args...)}
	receipt.Effective, err = recordDriverInputs(cwd, environment, args)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return writeCompileReceipt(path, output, raw)
}

func verifyCompileReceipt(c BuildContext, r compileReceipt, cwd string, environment, args []string, executableSHA string) error {
	if len(args) == 0 || args[0] != "test" {
		return unsupported("missing driver compiler arguments")
	}
	if r.ProgramSHA != c.GoSHA || r.Directory != cwd || r.EnvironmentSHA != environmentDigest(environment) || !reflect.DeepEqual(r.Args, args) || r.ExecutableSHA != executableSHA {
		return unsupported("executed compiler recipe or executable mismatch")
	}
	var goflags string
	for _, entry := range environment {
		if value, ok := strings.CutPrefix(entry, "GOFLAGS="); ok {
			goflags = value
		}
	}
	envFlags, err := splitFlags(goflags)
	if err != nil {
		return err
	}
	actualEnv, _, err := classifyFlags(envFlags)
	if err != nil {
		return err
	}
	wantEnv := []string{}
	for _, flag := range c.CompilerEnvironmentFlags {
		if !strings.HasPrefix(flag, "-overlay=") {
			wantEnv = append(wantEnv, flag)
		}
	}
	if !reflect.DeepEqual(actualEnv, wantEnv) {
		return unsupported("captured GOFLAGS compiler inputs lost")
	}
	actualCommand, _, err := classifyFlags(r.Args[1:])
	if err != nil {
		return err
	}
	next := 0
	for _, flag := range c.CompilerFlags {
		if strings.HasPrefix(flag, "-overlay=") {
			continue
		}
		for next < len(actualCommand) && actualCommand[next] != flag {
			next++
		}
		if next == len(actualCommand) {
			return unsupported("captured compiler flag lost: " + flag)
		}
		next++
	}
	_, mode, err := classifyFlags(append(append([]string(nil), envFlags...), r.Args[1:]...))
	if err != nil {
		return err
	}
	want := c.Mode
	if want.Cover && want.CoverPkg == "" {
		want.CoverPkg = "./internal/cli"
	}
	if mode != want {
		return unsupported("executed compiler mode differs from captured request")
	}
	return nil
}

func readCompileReceipt(path string) (compileReceipt, []byte, error) {
	var r compileReceipt
	raw, err := os.ReadFile(path)
	if err != nil {
		return r, nil, unsupported("missing executed compiler receipt: " + err.Error())
	}
	if err = json.Unmarshal(raw, &r); err != nil {
		return r, nil, err
	}
	return r, raw, nil
}
