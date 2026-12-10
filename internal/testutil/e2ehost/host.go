// Package e2ehost owns invocation-local host builds and CPU accounting for the E2E harness.
package e2ehost

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode"
)

// Env carries a manifest only to tests participating in one serialized test invocation.
const Env = "WEFT_E2E_HOST_MANIFEST"

const (
	Tag        = "weft_test_host"
	hostImport = "wefthq.dev/weft/cmd/weft"
)

type manifest struct {
	Root, Binary, SHA256 string
}

// Build compiles a tagged test host for the shared runner or a single TestMain.
// The caller owns dir and must retain it until every consuming test has exited.
// This deliberately does not reuse the repository-root binary or a persistent cache.
func Build(root, dir string) (string, error) {
	root, err := canonicalRoot(root)
	if err != nil {
		return "", err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	name := "weft"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(dir, name)
	if err := BuildBinary(context.Background(), root, binary, nil); err != nil {
		return "", err
	}
	if err := os.Chmod(binary, 0500); err != nil {
		return "", err
	}
	digest, err := checksum(binary)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(manifest{Root: root, Binary: binary, SHA256: digest})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "host.json")
	if err := os.WriteFile(path, data, 0400); err != nil {
		return "", err
	}
	return path, nil
}

// Resolve refuses foreign checkouts, missing artifacts and modified binaries.
// A supplied but invalid manifest is an error, never a fallback to another host.
func Resolve(path, root string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("E2E host manifest must be absolute")
	}
	root, err := canonicalRoot(root)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return "", err
	}
	if m.Root != root {
		return "", fmt.Errorf("E2E host belongs to a different checkout")
	}
	if !filepath.IsAbs(m.Binary) || filepath.Dir(m.Binary) != filepath.Dir(path) {
		return "", fmt.Errorf("E2E host must be beside its invocation manifest")
	}
	info, err := os.Lstat(m.Binary)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && (info.Mode().Perm()&0222 != 0 || info.Mode().Perm()&0100 == 0)) {
		return "", fmt.Errorf("E2E host must be a read-only executable file")
	}
	digest, err := checksum(m.Binary)
	if err != nil {
		return "", err
	}
	if digest != m.SHA256 {
		return "", fmt.Errorf("E2E host checksum mismatch")
	}
	if err := VerifyBinary(m.Binary); err != nil {
		return "", err
	}
	return m.Binary, nil
}

// BuildBinary preserves caller-owned flags and environment for specialty fixtures.
func BuildBinary(ctx context.Context, root, output string, env []string, flags ...string) error {
	cmd := exec.CommandContext(ctx, "go", "build")
	cmd.Dir, cmd.Env = root, env
	tagged, err := BuildFlags(ctx, cmd.Path, root, env, flags)
	if err != nil {
		return err
	}
	cmd.Args = append(cmd.Args, tagged...)
	cmd.Args = append(cmd.Args, "-o", output, "./cmd/weft")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build E2E host: %w\n%s", err, out)
	}
	if !filepath.IsAbs(output) {
		output = filepath.Join(root, output)
	}
	return VerifyBinary(output)
}

// BuildDevelopment runs the real Make recipe in an owned source snapshot.
// Only make and its descendants receive the augmented GOFLAGS.
func BuildDevelopment(ctx context.Context, root string, env []string) error {
	goflags, err := effectiveGoFlags(ctx, "go", root, env)
	if err != nil {
		return err
	}
	tag, err := requiredTagFlag(goflags, nil)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "make", "build")
	cmd.Dir, cmd.Env = root, env
	cmd.Env = append(cmd.Environ(), "GOFLAGS="+strings.TrimSpace(goflags+" "+tag))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	return VerifyBinary(filepath.Join(root, "weft"))
}

// IsHostTarget recognizes the host package spellings used by test build owners.
func IsHostTarget(target string) bool {
	target = filepath.ToSlash(filepath.Clean(target))
	return target == "cmd/weft" || strings.HasSuffix(target, "/cmd/weft")
}

// BuildFlags computes the mandatory tag before the owner builds or keys a cache.
func BuildFlags(ctx context.Context, goPath, root string, env, flags []string) ([]string, error) {
	goflags, err := effectiveGoFlags(ctx, goPath, root, env)
	if err != nil {
		return nil, err
	}
	tag, err := requiredTagFlag(goflags, flags)
	if err != nil {
		return nil, err
	}
	if len(flags) > 0 && flags[len(flags)-1] == tag {
		return flags, nil
	}
	return append(slices.Clone(flags), tag), nil
}

func effectiveGoFlags(ctx context.Context, goPath, root string, env []string) (string, error) {
	for n := len(env) - 1; n >= 0; n-- {
		if value, ok := strings.CutPrefix(env[n], "GOFLAGS="); ok {
			return value, nil
		}
	}
	cmd := exec.CommandContext(ctx, goPath, "env", "GOFLAGS")
	cmd.Dir, cmd.Env = root, env
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read test host GOFLAGS: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func requiredTagFlag(goflags string, flags []string) (string, error) {
	var effective []string
	for raw := strings.TrimSpace(goflags); raw != ""; raw = strings.TrimSpace(raw) {
		if raw[0] == '\'' || raw[0] == '"' {
			end := strings.IndexByte(raw[1:], raw[0])
			if end < 0 || (end+2 < len(raw) && !unicode.IsSpace(rune(raw[end+2]))) {
				return "", fmt.Errorf("invalid quoted GOFLAGS token")
			}
			effective = append(effective, raw[1:end+1])
			raw = raw[end+2:]
			continue
		}
		end := strings.IndexFunc(raw, unicode.IsSpace)
		if end < 0 {
			effective = append(effective, raw)
			break
		}
		effective = append(effective, raw[:end])
		raw = raw[end:]
	}
	effective = append(effective, flags...)
	var tags string
	for n := 0; n < len(effective); n++ {
		flag := strings.TrimPrefix(effective[n], "-")
		flag = strings.TrimPrefix(flag, "-")
		if value, ok := strings.CutPrefix(flag, "tags="); ok {
			tags = value
		} else if flag == "tags" && n+1 < len(effective) {
			n++
			tags = effective[n]
		}
	}
	values := splitTags(tags)
	if !slices.Contains(values, Tag) {
		values = append(values, Tag)
	}
	return "-tags=" + strings.Join(values, ","), nil
}

func splitTags(tags string) []string {
	return strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// VerifyBinary checks real host identity and native-backend exclusion before execution.
func VerifyBinary(binary string) error {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return fmt.Errorf("read test host build metadata: %w", err)
	}
	if info.Path != hostImport {
		return fmt.Errorf("test host has unexpected main package %q", info.Path)
	}
	for _, dependency := range info.Deps {
		if dependency.Path == "github.com/zalando/go-keyring" {
			return fmt.Errorf("test host links native go-keyring")
		}
	}
	for _, setting := range info.Settings {
		if setting.Key == "-tags" && slices.Contains(splitTags(setting.Value), Tag) {
			return nil
		}
	}
	return fmt.Errorf("test host was built without %s", Tag)
}

func canonicalRoot(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func checksum(path string) (digest string, result error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := f.Close(); err != nil && result == nil {
			result = err
		}
	}()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
