// Package moduleproxy prepares Go module artifacts from Git trees for checks
// and publication rehearsal.
package moduleproxy

import (
	archivezip "archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"golang.org/x/mod/sumdb/dirhash"
	"golang.org/x/mod/zip"
)

const rootModule = "wefthq.dev/weft"

// PublishedEnv selects normal Go resolution for checks after publication.
const PublishedEnv = "WEFT_CHECK_PUBLISHED_MODULES"

var nested = []string{"core", "sdlc-contract"}

// ErrCheckout denotes a finding in the publication inputs.
var ErrCheckout = errors.New("invalid publication checkout")

// Pack writes the proxy files for one version from a Git commit or tree.
func Pack(repo, revision, subdir, version, proxy string, timestamp time.Time) error {
	return pack(repo, nil, revision, subdir, version, proxy, timestamp)
}

func pack(repo string, env []string, revision, subdir, version, proxy string, timestamp time.Time) error {
	if subdir != "" && subdir != "core" && subdir != "sdlc-contract" {
		return fmt.Errorf("unknown module directory %q", subdir)
	}
	path := rootModule
	if subdir != "" {
		path += "/" + subdir
	}
	if err := module.Check(path, version); err != nil {
		return err
	}
	if semver.Canonical(version) != version || semver.Prerelease(version) != "" {
		return fmt.Errorf("%s requires a canonical stable version, got %q", path, version)
	}
	mod, err := gitInput(repo, env, nil, "show", revision+":"+filepath.ToSlash(filepath.Join(subdir, "go.mod")))
	if err != nil {
		return err
	}
	if modfile.ModulePath(mod) != path {
		return fmt.Errorf("%s at %s declares %q, expected %q", subdir, revision, modfile.ModulePath(mod), path)
	}
	base := filepath.Join(proxy, path, "@v", version)
	if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
		return err
	}
	out, err := os.Create(base + ".zip")
	if err != nil {
		return err
	}
	if err := errors.Join(createZip(out, module.Version{Path: path, Version: version}, repo, env, revision, subdir), out.Close()); err != nil {
		return err
	}
	if err := os.WriteFile(base+".mod", mod, 0600); err != nil {
		return err
	}
	metadata, err := json.Marshal(struct {
		Version string
		Time    time.Time
	}{version, timestamp.UTC()})
	if err != nil {
		return err
	}
	return os.WriteFile(base+".info", metadata, 0600)
}

// The pinned x/mod CreateFromVCS assumes .git is a directory in repo.
// Use Git's archive command directly and let x/mod apply module zip rules.
func createZip(out io.Writer, version module.Version, repo string, env []string, revision, subdir string) error {
	args := []string{"-c", "core.autocrlf=input", "-c", "core.eol=lf", "archive", "--format=zip", revision}
	if subdir != "" {
		args = append(args, "--", subdir)
	}
	raw, err := gitInput(repo, env, nil, args...)
	if err != nil {
		return err
	}
	archive, err := archivezip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return err
	}
	var files []zip.File
	hasLicense := false
	for _, file := range archive.File {
		if file.FileInfo().IsDir() {
			continue
		}
		name := file.Name
		if subdir != "" {
			var ok bool
			name, ok = strings.CutPrefix(name, subdir+"/")
			if !ok {
				continue
			}
		}
		hasLicense = hasLicense || name == "LICENSE"
		files = append(files, archiveFile{name: name, file: file})
	}
	if subdir != "" && !hasLicense {
		// Go inherits the repository license when the nested module has none.
		license, err := gitInput(repo, env, nil, "ls-tree", revision, "--", "LICENSE")
		if err != nil {
			return err
		}
		if len(license) != 0 {
			raw, err := gitInput(repo, env, nil, "cat-file", "blob", revision+":LICENSE")
			if err != nil {
				return err
			}
			files = append(files, licenseFile(raw))
		}
	}
	return zip.Create(out, version, files)
}

type archiveFile struct {
	name string
	file *archivezip.File
}

func (f archiveFile) Path() string                 { return f.name }
func (f archiveFile) Lstat() (fs.FileInfo, error)  { return f.file.FileInfo(), nil }
func (f archiveFile) Open() (io.ReadCloser, error) { return f.file.Open() }

type licenseFile []byte

func (f licenseFile) Path() string { return "LICENSE" }
func (f licenseFile) Lstat() (fs.FileInfo, error) {
	return (&archivezip.FileHeader{Name: "LICENSE", UncompressedSize64: uint64(len(f))}).FileInfo(), nil
}
func (f licenseFile) Open() (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(f)), nil
}

func git(repo string, args ...string) ([]byte, error) {
	return gitInput(repo, nil, nil, args...)
}

func gitInput(repo string, env []string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"--no-optional-locks"}, args...)...)
	cmd.Dir, cmd.Env, cmd.Stdin = repo, env, bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(exit.Stderr))
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

func readPins(repo string) (map[string]string, error) {
	raw, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	if err != nil {
		return nil, err
	}
	file, err := modfile.Parse("go.mod", raw, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCheckout, err)
	}
	if file.Module == nil || file.Module.Mod.Path != rootModule || len(file.Replace) != 0 {
		return nil, fmt.Errorf("%w: expected the %s root module without replacements", ErrCheckout, rootModule)
	}
	pins := make(map[string]string, len(file.Require))
	for _, req := range file.Require {
		pins[req.Mod.Path] = req.Mod.Version
	}
	return pins, nil
}

func moduleHashes(base string) (zipSum, modSum string, err error) {
	mod, err := os.ReadFile(base + ".mod")
	if err != nil {
		return "", "", err
	}
	modSum, err = dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(mod)), nil
	})
	if err != nil {
		return "", "", err
	}
	zipSum, err = dirhash.HashZip(base+".zip", dirhash.Hash1)
	if err != nil {
		return "", "", err
	}
	return zipSum, modSum, nil
}

func verifySums(base, path, version string, sums []byte) error {
	zipSum, modSum, err := moduleHashes(base)
	if err != nil {
		return err
	}
	for _, entry := range []struct{ version, sum string }{{version, zipSum}, {version + "/go.mod", modSum}} {
		line := path + " " + entry.version + " " + entry.sum
		if !strings.Contains("\n"+string(sums), "\n"+line+"\n") {
			return fmt.Errorf("%w: %s@%s checksum does not match go.sum (archive has %s). Stage the nested changes and run %s", ErrCheckout, path, entry.version, entry.sum, refreshTarget)
		}
	}
	return nil
}

const refreshTarget = "make refresh-publication-sums"

// Prefetch validates the prospective artifacts and primes the module cache.
func Prefetch(repo string) error {
	if os.Getenv(PublishedEnv) == "1" {
		return nil
	}
	return prepare(repo, prefetchArchives)
}

// RefreshSums writes the prospective checksums for the staged nested trees.
func RefreshSums(repo string) error {
	if os.Getenv(PublishedEnv) == "1" {
		return fmt.Errorf("%w: release a new nested module version after publication", ErrCheckout)
	}
	return prepare(repo, refreshSums)
}

// CheckSums validates the staged publication inputs without populating a cache.
func CheckSums(repo string) error {
	if os.Getenv(PublishedEnv) == "1" {
		return nil
	}
	return prepare(repo, checkArchives)
}

type preparation uint8

const (
	prefetchArchives preparation = iota
	refreshSums
	checkArchives
)

func prepare(repo string, operation preparation) error {
	refresh := operation == refreshSums
	pins, err := readPins(repo)
	if err != nil {
		return err
	}
	sumsPath := filepath.Join(repo, "go.sum")
	sums, err := os.ReadFile(sumsPath)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "weft-publication-modules-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	source, env, revision, err := stagedTree(repo, scratch)
	if err != nil {
		return err
	}
	proxy := filepath.Join(scratch, "proxy")
	// --refresh-sums includes origin's tags; the offline --check-sums and
	// prefetch paths read local tags only.
	tags, err := publicationTags(repo, refresh)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCheckout, err)
	}
	args := []string{"mod", "download", "-json"}
	for _, subdir := range nested {
		path := rootModule + "/" + subdir
		version := pins[path]
		if semver.Canonical(version) != version || semver.Prerelease(version) != "" || version == "" {
			return fmt.Errorf("%w: %s requires a canonical stable pin, got %q", ErrCheckout, path, version)
		}
		if err := pack(source, env, revision, subdir, version, proxy, time.Unix(0, 0)); err != nil {
			return err
		}
		stagedBase := filepath.Join(proxy, path, "@v", version)
		if err := checkPublished(repo, scratch, stagedBase, subdir, version, path, tags); err != nil {
			return err
		}
		if !refresh {
			if err := verifySums(stagedBase, path, version, sums); err != nil {
				return err
			}
		}
		args = append(args, path+"@"+version)
	}
	if operation == checkArchives {
		return nil
	}
	// Read Go's reported checksums for the downloaded versions as well. A
	// warm cache must agree with the same sums as the checkout archives.
	cmd := exec.Command("go", args...)
	cmd.Dir = scratch
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPROXY="+fileProxyURL(proxy),
		"GONOPROXY=none", "GONOSUMDB="+rootModule+"/*")
	if refresh {
		cmd.Env = append(cmd.Env, "GOMODCACHE="+filepath.Join(scratch, "mod"), "GOFLAGS=-modcacherw")
	}
	download, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("download checked publication modules: %w\n%s%s", err, download, exit.Stderr)
		}
		return fmt.Errorf("download checked publication modules: %w", err)
	}
	checked, err := downloadedSums(download, pins)
	if err != nil {
		return err
	}
	if !refresh {
		for _, line := range strings.Split(strings.TrimSuffix(checked, "\n"), "\n") {
			if !strings.Contains("\n"+string(sums), "\n"+line+"\n") {
				return fmt.Errorf("%w: cached publication sum differs from go.sum: %s", ErrCheckout, line)
			}
		}
		return nil
	}
	var updated strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n") {
		path, _, _ := strings.Cut(line, " ")
		if line != "" && path != rootModule+"/core" && path != rootModule+"/sdlc-contract" {
			fmt.Fprintln(&updated, line)
		}
	}
	updated.WriteString(checked)
	out, err := os.CreateTemp(repo, ".publication-sums-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(out.Name()) }()
	if err := out.Chmod(0644); err != nil {
		_ = out.Close()
		return err
	}
	_, writeErr := out.WriteString(updated.String())
	if err := errors.Join(writeErr, out.Close()); err != nil {
		return err
	}
	return os.Rename(out.Name(), sumsPath)
}

func downloadedSums(data []byte, pins map[string]string) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var sums strings.Builder
	for _, subdir := range nested {
		var record struct{ Path, Version, Sum, GoModSum string }
		if err := decoder.Decode(&record); err != nil {
			return "", fmt.Errorf("read downloaded module checksums: %w", err)
		}
		path := rootModule + "/" + subdir
		if record.Path != path || record.Version != pins[path] || record.Sum == "" || record.GoModSum == "" {
			return "", fmt.Errorf("missing download checksums for %s@%s", path, pins[path])
		}
		fmt.Fprintf(&sums, "%s %s %s\n%s %s/go.mod %s\n", path, record.Version, record.Sum, path, record.Version, record.GoModSum)
	}
	return sums.String(), nil
}

func fileProxyURL(dir string) string {
	path := filepath.ToSlash(dir)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}
