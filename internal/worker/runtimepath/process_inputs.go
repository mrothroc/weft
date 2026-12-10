package runtimepath

import (
	"os"
	"runtime"
	"strings"
)

// ProcessInputs belongs to one invocation. Paths retains the existing path
// owner's raw settings; resolution and filesystem validation remain lazy.
type ProcessInputs struct {
	Paths         Inputs
	WorkingDir    string
	WorkingDirErr error
}

// CaptureProcess is the composition-root adapter. Never retain its result in a
// package variable: a later invocation may have a different HOME or directory.
func CaptureProcess() ProcessInputs {
	paths := Capture()
	cwd, err := os.Getwd()
	return ProcessInputs{Paths: paths, WorkingDir: cwd, WorkingDirErr: err}
}

func (i ProcessInputs) Clone() ProcessInputs {
	i.Paths.Environment = append([]string(nil), i.Paths.Environment...)
	return i
}

func (i ProcessInputs) Environ() []string { return append([]string(nil), i.Paths.Environment...) }

// LookupEnv preserves absent versus present-empty and the platform's key rules.
func (i ProcessInputs) LookupEnv(key string) (string, bool) {
	for n := len(i.Paths.Environment) - 1; n >= 0; n-- {
		entry := i.Paths.Environment[n]
		offset := 0
		if strings.HasPrefix(entry, "=") {
			offset = 1
		}
		at := strings.IndexByte(entry[offset:], '=')
		if at < 0 {
			continue
		}
		at += offset
		name := entry[:at]
		if name == key || runtime.GOOS == "windows" && strings.EqualFold(name, key) {
			return entry[at+1:], true
		}
	}
	return "", false
}
