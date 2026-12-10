package enrollmenttest

import (
	"runtime"
	"strings"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// Only explicit heavy fixtures use this value. Legacy fixtures retain their
// original per-test process setup and serial scheduling.
type Inputs struct{ runtimepath.Inputs }

func CaptureInputs() Inputs { return Inputs{runtimepath.Capture()} }

func inputsOrCapture(base []Inputs) Inputs {
	if len(base) > 0 {
		return base[0].Clone()
	}
	return CaptureInputs()
}

func (i Inputs) Clone() Inputs {
	i.Environment = append([]string(nil), i.Environment...)
	return i
}

func (i Inputs) Environ() []string { return append([]string(nil), i.Environment...) }

func (i Inputs) Getenv(key string) string {
	value, _ := (runtimepath.ProcessInputs{Paths: i.Inputs}).LookupEnv(key)
	return value
}

func (i Inputs) WithEnv(key string, value *string) Inputs {
	i = i.Clone()
	env := make([]string, 0, len(i.Environment)+1)
	for _, entry := range i.Environment {
		name, _, _ := strings.Cut(entry, "=")
		if name == key || runtime.GOOS == "windows" && strings.EqualFold(name, key) {
			continue
		}
		env = append(env, entry)
	}
	if value != nil {
		env = append(env, key+"="+*value)
	}
	i.Environment = env
	return i
}

func WithEnvironment(i Inputs, key, value string) Inputs {
	i = i.WithEnv(key, &value)
	switch key {
	case "HOME":
		if runtime.GOOS != "windows" {
			i.Home = value
			i.HomeErr = nil
		}
	case "USERPROFILE":
		if runtime.GOOS == "windows" {
			i.Home = value
			i.HomeErr = nil
		}
	case "TMPDIR":
		if runtime.GOOS != "windows" {
			i.TempDir = value
		}
	case runtimepath.Env:
		i.RuntimeDir = value
	case runtimepath.AuthorityEnv:
		i.AuthorityDir = value
	}
	return i
}
