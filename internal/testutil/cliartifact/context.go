package cliartifact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type BuildContext struct {
	SourceGit sourceGit

	GoShim                                                                  string
	Schema                                                                  int
	Cwd, Root, Go, GoSHA, SourceSHA                                         string
	CommandFlags, EnvironmentFlags, CompilerFlags, CompilerEnvironmentFlags []string
	BuildEnvironment                                                        map[string]string
	Inputs                                                                  map[string]string
	UnresolvedTools                                                         map[string]string `json:"unresolved_tools,omitempty"`
	Mode                                                                    BuildMode
}
type BuildMode struct {
	Race, Cover                        bool
	CoverMode, CoverPkg, Tags, GCFlags string
}
type DriverAttestation struct {
	Toolchain                string
	TagProbe                 bool
	Digest, ExecutableSHA    string
	Race                     bool
	CoverMode, Tags, GCFlags string
}

func contextDigest(c BuildContext) string {
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func unsupported(message string) error {
	return fmt.Errorf("unsupported_test_build_configuration: %s", message)
}

func classifyFlags(tokens []string) ([]string, BuildMode, error) {
	compile := []string{}
	mode := BuildMode{}
	boolBuild := map[string]bool{"a": true, "n": true, "v": true, "x": true, "race": true, "msan": true, "asan": true, "cover": true, "modcacherw": true, "trimpath": true, "linkshared": true, "work": true}
	valueBuild := map[string]bool{"p": true, "covermode": true, "coverpkg": true, "asmflags": true, "buildmode": true, "buildvcs": true, "compiler": true, "gccgoflags": true, "gcflags": true, "installsuffix": true, "ldflags": true, "mod": true, "modfile": true, "overlay": true, "pgo": true, "pkgdir": true, "tags": true, "toolexec": true}
	runtimeBool := map[string]bool{"benchmem": true, "failfast": true, "short": true, "fullpath": true, "json": true, "c": true}
	runtimeValue := map[string]bool{"exec": true, "fuzz": true, "fuzztime": true, "fuzzminimizetime": true, "bench": true, "benchtime": true, "count": true, "timeout": true, "parallel": true, "shuffle": true, "run": true, "skip": true, "list": true, "cpu": true, "vet": true, "o": true, "args": true, "coverprofile": true, "cpuprofile": true, "memprofile": true, "memprofilerate": true, "mutexprofile": true, "mutexprofilefraction": true, "blockprofile": true, "blockprofilerate": true, "trace": true, "outputdir": true}
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if token == "--" || token == "-args" {
			break
		}
		if !strings.HasPrefix(token, "-") {
			continue
		}
		name, value, equal := strings.Cut(strings.TrimLeft(token, "-"), "=")
		name = strings.TrimPrefix(name, "test.")
		if !boolBuild[name] && !valueBuild[name] && !runtimeBool[name] && !runtimeValue[name] {
			return nil, mode, unsupported("unknown flag " + name)
		}
		if valueBuild[name] || runtimeValue[name] {
			if !equal {
				i++
				if i >= len(tokens) {
					return nil, mode, unsupported("missing flag value " + name)
				}
				value = tokens[i]
			}
		} else if !equal {
			value = "true"
		}
		if boolBuild[name] || runtimeBool[name] {
			if _, err := strconv.ParseBool(value); err != nil {
				return nil, mode, unsupported("invalid boolean " + name)
			}
		}
		if boolBuild[name] || valueBuild[name] {
			compile = append(compile, "-"+name+"="+value)
		}
		switch name {
		case "race":
			mode.Race = value == "true"
		case "cover":
			mode.Cover = value == "true"
		case "coverprofile", "covermode", "coverpkg":
			mode.Cover = true
		}
		switch name {
		case "covermode":
			mode.CoverMode = value
		case "coverpkg":
			mode.CoverPkg = value
		case "tags":
			mode.Tags = value
		case "gcflags":
			mode.GCFlags = value
		}
	}
	if mode.Cover && mode.CoverMode == "" {
		mode.CoverMode = "set"
		if mode.Race {
			mode.CoverMode = "atomic"
		}
	}
	return compile, mode, nil
}
func verifyDriverMode(c BuildContext, a DriverAttestation) error {
	if c.Schema != 1 || a.Digest != contextDigest(c) {
		return unsupported("attestation digest mismatch")
	}
	if expected := c.BuildEnvironment["GOVERSION"]; expected != "" && a.Toolchain != expected {
		return unsupported("compiled toolchain mismatch")
	}
	if a.Race != c.Mode.Race {
		return unsupported("race mode mismatch")
	}
	expectedCover := ""
	if c.Mode.Cover {
		expectedCover = c.Mode.CoverMode
	}
	if a.CoverMode != expectedCover {
		return unsupported("coverage mode mismatch")
	}
	probe := false
	for _, tag := range strings.Fields(strings.ReplaceAll(c.Mode.Tags, ",", " ")) {
		if tag == "p2bc1" {
			probe = true
		}
	}
	if a.TagProbe != probe {
		return unsupported("independent tag probe mismatch")
	}
	if a.Tags != c.Mode.Tags || a.GCFlags != c.Mode.GCFlags {
		return unsupported("tags/gcflags mismatch")
	}
	return nil
}
