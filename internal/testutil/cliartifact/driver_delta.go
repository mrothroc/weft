package cliartifact

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

// DriverDelta names the only declared CLI source variants.
type DriverDelta string

const (
	Default           DriverDelta = "default"
	EnrollmentOverlay DriverDelta = "enrollment-overlay"
	EnrollmentWAL     DriverDelta = "enrollment-wal"
)
const deltaKindEnv = "GO_WEFT_CLI_DRIVER_DELTA"
const deltaTagSource = "internal/testutil/cliartifact/driver_delta_tag.go"
const deltaEntrySource = "internal/cli/p2_driver_delta_tag_test.go"

// DriverInputFile binds a selected path, including required absence, to its content.
type DriverInputFile struct{ Path, SHA256 string }

// EffectiveDriverInputs binds the complete executed compiler selection.
type EffectiveDriverInputs struct {
	ContextDigest                            string
	Delta                                    DriverDelta
	Overlay                                  map[string]string
	Modfile, Modsum, Workspace, WorkspaceSum DriverInputFile
	EnvironmentFlags, CommandFlags           []string
	Mode                                     BuildMode
	Parallelism                              string
}
type driverPlan struct {
	Inputs             EffectiveDriverInputs
	Flags, Environment []string
	Overlay            map[string][]byte
}
type driverDeltaAttestation struct {
	Kind, ObservedKind     DriverDelta
	Digest, ObservedDigest string
}
type driverEvidence struct {
	DriverAttestation
	Delta driverDeltaAttestation
}

var observedDriverDelta driverDeltaAttestation

// ObserveDriverDelta is called by the separate CLI-package overlay's init,
// independently of the support package's compiled provenance constants.
func ObserveDriverDelta(kind DriverDelta, digest string) {
	if observedDriverDelta.ObservedDigest != "" {
		observedDriverDelta.ObservedDigest = "duplicate"
		return
	}
	observedDriverDelta.ObservedKind, observedDriverDelta.ObservedDigest = kind, digest
}
func observedDeltaEvidence() (driverDeltaAttestation, error) {
	a := observedDriverDelta
	a.Kind, a.Digest = compiledDriverDeltaKind, compiledDriverDelta
	if a.Digest == "" || a.Kind != a.ObservedKind || a.Digest != a.ObservedDigest {
		return a, unsupported("independent driver delta probe mismatch")
	}
	return a, nil
}
func effectiveDriverDigest(i EffectiveDriverInputs) string {
	raw, _ := json.Marshal(i)
	return bytesDigest(raw)
}
func verifyEffectiveDriverInputs(want, actual EffectiveDriverInputs) error {
	if !reflect.DeepEqual(want, actual) {
		return unsupported("effective driver inputs mismatch")
	}
	return nil
}
func verifyDeltaAttestation(i EffectiveDriverInputs, a driverDeltaAttestation) error {
	if a.Kind != i.Delta || a.ObservedKind != i.Delta || a.Digest != effectiveDriverDigest(i) || a.ObservedDigest != a.Digest {
		return unsupported("independent driver delta probe mismatch")
	}
	return nil
}
func driverProvenance(c BuildContext, i EffectiveDriverInputs) map[string][]byte {
	digest := effectiveDriverDigest(i)
	return map[string][]byte{
		filepath.Join(c.Root, "internal/testutil/cliartifact/build_context.go"): []byte(fmt.Sprintf("package cliartifact\nconst compiledBuildContext = %q\n", contextDigest(c))),
		filepath.Join(c.Root, deltaTagSource):                                   []byte(fmt.Sprintf("package cliartifact\nconst compiledDriverDelta = %q\nconst compiledDriverDeltaKind DriverDelta = %q\n", digest, i.Delta)),
		filepath.Join(c.Root, deltaEntrySource):                                 []byte(fmt.Sprintf("package cli\nimport \"wefthq.dev/weft/internal/testutil/cliartifact\"\nfunc init(){cliartifact.ObserveDriverDelta(%q,%q)}\n", i.Delta, digest)),
	}
}
func selectedDriverFlag(flags []string, name string) string {
	value := ""
	for _, flag := range flags {
		if s, ok := strings.CutPrefix(flag, "-"+name+"="); ok {
			value = s
		}
	}
	return value
}
func withoutDriverOverlay(flags []string) []string {
	result := []string{}
	for _, flag := range flags {
		if !strings.HasPrefix(flag, "-overlay=") {
			result = append(result, flag)
		}
	}
	return result
}
func driverFlagEnvironment(flags []string) (string, error) {
	words := []string{}
	for _, flag := range flags {
		if strings.Contains(flag, "'") {
			return "", unsupported("GOFLAGS single quote needs an exact replay encoding")
		}
		words = append(words, "'"+flag+"'")
	}
	return strings.Join(words, " "), nil
}
func driverInput(path, cwd string, optional bool) (DriverInputFile, error) {
	if path == "" || path == "off" {
		return DriverInputFile{Path: path}, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	path = filepath.Clean(path)
	raw, err := readSelectedInput(path)
	if optional && os.IsNotExist(err) {
		return DriverInputFile{Path: path}, nil
	}
	if err != nil {
		return DriverInputFile{}, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return DriverInputFile{}, err
	}
	return DriverInputFile{Path: resolved, SHA256: bytesDigest(raw)}, nil
}
func driverSourceRoots(c BuildContext, kind DriverDelta, privateModfile string) ([]string, error) {
	root, err := filepath.EvalSymlinks(c.Root)
	if err != nil {
		return nil, err
	}
	roots := []string{root}
	if kind != EnrollmentWAL {
		return roots, nil
	}
	raw, err := readSelectedInput(privateModfile)
	if err != nil {
		return nil, err
	}
	module, err := modfile.Parse(privateModfile, raw, nil)
	if err != nil {
		return nil, err
	}
	for _, r := range module.Replace {
		if r.Old.Path != "modernc.org/sqlite" || r.New.Version != "" {
			continue
		}
		if !filepath.IsAbs(r.New.Path) {
			return nil, unsupported("WAL SQLite replacement must be absolute")
		}
		path, err := filepath.EvalSymlinks(r.New.Path)
		if err != nil {
			return nil, err
		}
		parent, err := os.OpenRoot(filepath.Dir(path))
		if err != nil {
			return nil, err
		}
		info, err := parent.Stat(".")
		_ = parent.Close()
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) {
			return nil, unsupported("WAL SQLite replacement parent is not private")
		}
		roots = append(roots, path)
	}
	return roots, nil
}
func canonicalDriverSource(name, cwd string, roots []string) (string, error) {
	if !filepath.IsAbs(name) {
		name = filepath.Join(cwd, name)
	}
	name = filepath.Clean(name)
	resolved, err := filepath.EvalSymlinks(name)
	if os.IsNotExist(err) {
		parent, e := filepath.EvalSymlinks(filepath.Dir(name))
		if e != nil {
			return "", e
		}
		resolved = filepath.Join(parent, filepath.Base(name))
		err = nil
	}
	if err != nil {
		return "", err
	}
	for _, root := range roots {
		rel, e := filepath.Rel(root, resolved)
		if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return resolved, nil
		}
	}
	return "", unsupported("driver overlay key outside declared roots")
}
func driverOverlay(path, cwd string, roots []string) (map[string][]byte, error) {
	result := map[string][]byte{}
	identities := map[string]bool{}
	if path == "" {
		return result, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	files, err := readOverlay(path, cwd)
	if err != nil {
		return nil, err
	}
	for original, replacement := range files {
		key, err := canonicalDriverSource(original, cwd, roots)
		if err != nil {
			return nil, err
		}
		if identities[key] {
			return nil, unsupported("ambiguous driver overlay source alias")
		}
		identities[key] = true
		raw, err := readSelectedInput(replacement)
		if err != nil {
			return nil, err
		}
		result[filepath.Clean(original)] = raw
	}
	return result, nil
}
func protectedDriverOverlay(c BuildContext, overlay map[string][]byte) error {
	physical, err := filepath.EvalSymlinks(c.Root)
	if err != nil {
		return err
	}
	reserved := map[string]bool{}
	for _, relative := range []string{"internal/testutil/cliartifact/build_context.go", deltaTagSource, deltaEntrySource, "tools/cli-test-build-context/p2_fixture_entry_guard.go"} {
		reserved[filepath.Join(physical, relative)] = true
	}
	for name := range overlay {
		key, err := canonicalDriverSource(name, c.Cwd, []string{physical})
		// WAL's explicitly owned SQLite root cannot name a repository provenance key.
		if err == nil && reserved[key] {
			return unsupported("driver provenance overlay collision")
		}
	}
	return nil
}
func prepareDriverInputs(c BuildContext, kind DriverDelta, fixtureFlags, environment []string) (driverPlan, error) {
	p := driverPlan{}
	if kind != Default && kind != EnrollmentOverlay && kind != EnrollmentWAL {
		return p, unsupported("undeclared CLI source delta")
	}
	fixture, _, err := classifyFlags(fixtureFlags)
	if err != nil {
		return p, err
	}
	for _, flag := range fixture {
		if strings.HasPrefix(flag, "-overlay=") {
			continue
		}
		if flag == "-p=1" || flag == "-p=2" {
			continue
		}
		if kind == EnrollmentWAL && strings.HasPrefix(flag, "-modfile=") {
			continue
		}
		return p, unsupported("undeclared CLI source delta flag: " + flag)
	}
	parent := append(append([]string{}, c.CompilerEnvironmentFlags...), c.CompilerFlags...)
	if kind == EnrollmentWAL && selectedDriverFlag(parent, "modfile") != "" {
		return p, unsupported("parent modfile conflicts with EnrollmentWAL")
	}
	if kind == Default && len(fixture) != 0 {
		return p, unsupported("default CLI driver cannot take fixture flags")
	}
	if kind != Default && selectedDriverFlag(fixture, "overlay") == "" {
		return p, unsupported("CLI source delta missing overlay")
	}
	if kind == EnrollmentWAL && selectedDriverFlag(fixture, "modfile") == "" {
		return p, unsupported("WAL source delta missing modfile")
	}
	roots, err := driverSourceRoots(c, kind, selectedDriverFlag(fixture, "modfile"))
	if err != nil {
		return p, err
	}
	overlay, err := driverOverlay(selectedDriverFlag(parent, "overlay"), c.Cwd, roots)
	if err != nil {
		return p, err
	}
	delta, err := driverOverlay(selectedDriverFlag(fixture, "overlay"), c.Root, roots)
	if err != nil {
		return p, err
	}
	identities := map[string]bool{}
	for name := range overlay {
		key, err := canonicalDriverSource(name, c.Cwd, roots)
		if err != nil {
			return p, err
		}
		identities[key] = true
	}
	for name, raw := range delta {
		key, err := canonicalDriverSource(name, c.Root, roots)
		if err != nil {
			return p, err
		}
		if identities[key] {
			return p, unsupported("ordinary source overlay collision")
		}
		overlay[name] = raw
	}
	if err = protectedDriverOverlay(c, overlay); err != nil {
		return p, err
	}
	flags := append([]string{"test", "-c"}, withoutDriverOverlay(c.CompilerFlags)...)
	if c.Mode.Cover {
		flags = append(flags, "-cover", "-covermode="+c.Mode.CoverMode)
		if c.Mode.CoverPkg == "" {
			flags = append(flags, "-coverpkg=./internal/cli")
		}
	}
	// Keep captured flags intact and append only an enumerated stricter limit.
	limit := selectedDriverFlag(fixture, "p")
	if old := selectedDriverFlag(parent, "p"); old != "" && limit != "" {
		a, e := strconv.Atoi(old)
		if e != nil || a < 1 {
			return p, unsupported("invalid captured parallelism")
		}
		b, _ := strconv.Atoi(limit)
		if a < b {
			limit = old
		}
	}
	if limit != "" {
		flags = append(flags, "-p="+limit)
	}
	if mod := selectedDriverFlag(fixture, "modfile"); mod != "" {
		flags = append(flags, "-modfile="+mod)
	}
	env := append([]string(nil), environment...)
	for name, value := range c.BuildEnvironment {
		if name != "GOTOOLDIR" && name != "GOMOD" && name != "GOVERSION" {
			env = replaceEnv(env, name, value)
		}
	}
	if kind == EnrollmentWAL {
		env = replaceEnv(env, "GOWORK", "off")
	}
	goflags, err := driverFlagEnvironment(withoutDriverOverlay(c.CompilerEnvironmentFlags))
	if err != nil {
		return p, err
	}
	env = replaceEnv(env, "GOFLAGS", goflags)
	env = replaceEnv(env, deltaKindEnv, string(kind))
	env = replaceEnv(env, "GO_WEFT_CLI_COMPILE_REPLAY", "1")
	inputs, err := effectiveDriverInputs(c, kind, c.Root, env, flags, overlay)
	if err != nil {
		return p, err
	}
	for name, raw := range driverProvenance(c, inputs) {
		overlay[name] = raw
	}
	return driverPlan{Inputs: inputs, Flags: flags, Environment: env, Overlay: overlay}, nil
}
func effectiveDriverInputs(c BuildContext, kind DriverDelta, cwd string, env, args []string, overlay map[string][]byte) (EffectiveDriverInputs, error) {
	i := EffectiveDriverInputs{ContextDigest: contextDigest(c), Delta: kind, Overlay: map[string]string{}}
	tokens, err := splitFlags(environmentValue(env, "GOFLAGS"))
	if err != nil {
		return i, err
	}
	i.EnvironmentFlags, _, err = classifyFlags(tokens)
	if err != nil {
		return i, err
	}
	i.CommandFlags, _, err = classifyFlags(args)
	if err != nil {
		return i, err
	}
	all := append(append([]string{}, i.EnvironmentFlags...), i.CommandFlags...)
	_, i.Mode, err = classifyFlags(all)
	if err != nil {
		return i, err
	}
	i.Parallelism = selectedDriverFlag(all, "p")
	mod := selectedDriverFlag(all, "modfile")
	if mod == "" {
		mod = filepath.Join(c.Root, "go.mod")
	}
	i.Modfile, err = driverInput(mod, cwd, false)
	if err != nil {
		return i, err
	}
	i.Modsum, err = driverInput(strings.TrimSuffix(mod, ".mod")+".sum", cwd, true)
	if err != nil {
		return i, err
	}
	i.Workspace, err = driverInput(environmentValue(env, "GOWORK"), cwd, false)
	if err != nil {
		return i, err
	}
	if i.Workspace.Path != "" && i.Workspace.Path != "off" {
		i.WorkspaceSum, err = driverInput(i.Workspace.Path+".sum", cwd, true)
		if err != nil {
			return i, err
		}
	}
	i.EnvironmentFlags = withoutDriverOverlay(i.EnvironmentFlags)
	i.CommandFlags = withoutDriverOverlay(i.CommandFlags)
	roots, err := driverSourceRoots(c, kind, i.Modfile.Path)
	if err != nil {
		return i, err
	}
	executed := overlay == nil
	if overlay == nil {
		overlay, err = driverOverlay(selectedDriverFlag(all, "overlay"), cwd, roots)
		if err != nil {
			return i, err
		}
	}
	provenance := map[string][]byte{}
	for _, name := range []string{"internal/testutil/cliartifact/build_context.go", deltaTagSource, deltaEntrySource} {
		key := filepath.Join(c.Root, name)
		if raw, ok := overlay[key]; ok {
			provenance[key] = raw
		}
	}
	for name, raw := range overlay {
		if _, ok := provenance[name]; !ok {
			key, err := canonicalDriverSource(name, cwd, roots)
			if err != nil {
				return i, err
			}
			if _, duplicate := i.Overlay[key]; duplicate {
				return i, unsupported("ambiguous driver overlay source alias")
			}
			i.Overlay[key] = bytesDigest(raw)
		}
	}
	if executed || len(provenance) > 0 {
		expected := driverProvenance(c, i)
		if !reflect.DeepEqual(expected, provenance) {
			return i, unsupported("driver delta provenance mismatch")
		}
	}
	return i, nil
}
func recordDriverInputs(cwd string, env, args []string) (*EffectiveDriverInputs, error) {
	kind := DriverDelta(environmentValue(env, deltaKindEnv))
	if kind == "" {
		return nil, nil
	}
	raw, err := readSelectedInput(environmentValue(env, contextEnv))
	if err != nil {
		return nil, err
	}
	var c BuildContext
	if err = json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if c.Schema != 1 {
		return nil, unsupported("invalid driver receipt context")
	}
	inputs, err := effectiveDriverInputs(c, kind, cwd, env, args, nil)
	if err != nil {
		return nil, err
	}
	return &inputs, nil
}
