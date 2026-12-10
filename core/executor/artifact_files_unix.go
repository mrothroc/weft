//go:build linux || darwin

package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
	"wefthq.dev/weft/core/process"
)

const ArtifactPlatformSupported = true

type artifactSlot struct {
	parent int
	leaf   string
	output process.OutputArtifact
}

// ArtifactFiles pins descriptors from before execution through frozen collection.
// It never resolves an engine-controlled path through a symlink.
type ArtifactFiles struct {
	root        int
	rootPath    string
	rootStat    unix.Stat_t
	slots       []artifactSlot
	createdDirs []string
}

// CreatedDirectories returns workspace-relative slash paths created by Prepare.
func (c *ArtifactFiles) CreatedDirectories() []string { return slices.Clone(c.createdDirs) }

func artifactIO(err error) error {
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return ArtifactFailure("ARTIFACT_PATH_UNSAFE", err)
	}
	return ArtifactFailure("ARTIFACT_PATH_INVALID", err)
}
func PrepareArtifactFiles(root string, outputs []process.OutputArtifact) (*ArtifactFiles, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, artifactIO(fmt.Errorf("canonical absolute workspace root required"))
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, artifactIO(err)
	}
	c := &ArtifactFiles{root: fd, rootPath: root}
	if err = unix.Fstat(fd, &c.rootStat); err != nil {
		c.Close()
		return nil, artifactIO(err)
	}
	fail := func(err error) (*ArtifactFiles, error) { c.Close(); return nil, err }
	for _, o := range outputs {
		if err := process.ValidateArtifactPath(o.Path); err != nil {
			return fail(artifactIO(err))
		}
		parts := strings.Split(o.Path, "/")
		parent, err := unix.Dup(fd)
		if err != nil {
			return fail(artifactIO(err))
		}
		for i, part := range parts[:len(parts)-1] {
			if err = unix.Mkdirat(parent, part, 0700); err == nil {
				c.createdDirs = append(c.createdDirs, strings.Join(parts[:i+1], "/"))
			} else if !errors.Is(err, unix.EEXIST) {
				// Preserve the primary failure; this descriptor only needs best-effort cleanup.
				_ = unix.Close(parent)
				return fail(artifactIO(err))
			}
			next, e := unix.Openat(parent, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			closeErr := unix.Close(parent)
			if e != nil || closeErr != nil {
				if e == nil {
					// The walk failed on close; release the newly opened descriptor.
					_ = unix.Close(next)
				}
				return fail(artifactIO(errors.Join(e, closeErr)))
			}
			parent = next
		}
		leaf := parts[len(parts)-1]
		var st unix.Stat_t
		err = unix.Fstatat(parent, leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == nil {
			if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
				// The unsafe artifact is already refused; release the directory best-effort.
				_ = unix.Close(parent)
				return fail(ArtifactFailure("ARTIFACT_PATH_UNSAFE", fmt.Errorf("unsafe previous artifact")))
			}
			if err = unix.Unlinkat(parent, leaf, 0); err != nil {
				// Preserve the primary failure; this descriptor only needs best-effort cleanup.
				_ = unix.Close(parent)
				return fail(artifactIO(err))
			}
		} else if !errors.Is(err, unix.ENOENT) {
			// Preserve the stat failure while releasing the directory best-effort.
			_ = unix.Close(parent)
			return fail(artifactIO(err))
		}
		c.slots = append(c.slots, artifactSlot{parent: parent, leaf: leaf, output: o})
	}
	return c, nil
}
func (c *ArtifactFiles) Close() {
	for _, s := range c.slots {
		if err := unix.Close(s.parent); err != nil {
			slog.Warn("close artifact directory descriptor", "artifact", s.output.Name, "error", err)
		}
	}
	c.slots = nil
	if c.root >= 0 {
		if err := unix.Close(c.root); err != nil {
			slog.Warn("close artifact root descriptor", "error", err)
		}
		c.root = -1
	}
}

// RecoveryObservations never opens output bytes. Even invalid or partial files
// merit preservation; only proven absence permits ordinary failure cleanup.
func (c *ArtifactFiles) RecoveryObservations(uncertain bool) ([]ArtifactRecoveryOutput, bool) {
	result := make([]ArtifactRecoveryOutput, 0, len(c.slots))
	hold := false
	for _, slot := range c.slots {
		observation := "unknown"
		if c.verifyParent(slot) == nil {
			var st unix.Stat_t
			err := unix.Fstatat(slot.parent, slot.leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
			switch {
			case errors.Is(err, unix.ENOENT) && !uncertain:
				observation = "absent"
			case err == nil:
				observation = "present"
				if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
					observation = "unsafe"
				}
			}
		}
		if observation != "absent" {
			hold = true
		}
		result = append(result, ArtifactRecoveryOutput{Name: slot.output.Name, Path: slot.output.Path, Observation: observation})
	}
	return result, hold
}
func (c *ArtifactFiles) Collect() ([]ArtifactFile, error) {
	var root unix.Stat_t
	if err := unix.Lstat(c.rootPath, &root); err != nil || root.Dev != c.rootStat.Dev || root.Ino != c.rootStat.Ino {
		return nil, ArtifactFailure("ARTIFACT_CHANGED", fmt.Errorf("workspace root changed"))
	}
	var result []ArtifactFile
	total := 0
	for _, slot := range c.slots {
		if err := c.verifyParent(slot); err != nil {
			return nil, err
		}
		fd, err := unix.Openat(slot.parent, slot.leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) {
			return nil, ArtifactFailure("ARTIFACT_MISSING", err)
		}
		if err != nil {
			return nil, artifactIO(err)
		}
		if fd < 0 {
			return nil, artifactIO(fmt.Errorf("open returned a negative artifact descriptor"))
		}
		file := os.NewFile(uintptr(fd), slot.leaf)
		var before, after, linked unix.Stat_t
		err = unix.Fstat(fd, &before)
		if err != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 {
			return nil, ArtifactFailure("ARTIFACT_NOT_REGULAR", errors.Join(fmt.Errorf("single-link regular file required"), err, file.Close()))
		}
		if before.Size > MaxArtifactBytes {
			return nil, ArtifactFailure("ARTIFACT_TOO_LARGE", errors.Join(fmt.Errorf("file limit"), file.Close()))
		}
		data, err := io.ReadAll(io.LimitReader(file, MaxArtifactBytes+1))
		statErr := unix.Fstat(fd, &after)
		linkErr := unix.Fstatat(slot.parent, slot.leaf, &linked, unix.AT_SYMLINK_NOFOLLOW)
		err = errors.Join(err, file.Close())
		if err != nil {
			return nil, ArtifactFailure("ARTIFACT_READ_FAILED", err)
		}
		if len(data) > MaxArtifactBytes {
			return nil, ArtifactFailure("ARTIFACT_TOO_LARGE", fmt.Errorf("file limit"))
		}
		if statErr != nil || linkErr != nil || before.Size != after.Size || before.Mtim != after.Mtim || before.Ctim != after.Ctim || after.Nlink != 1 || after.Dev != linked.Dev || after.Ino != linked.Ino || after.Size != int64(len(data)) {
			return nil, ArtifactFailure("ARTIFACT_CHANGED", fmt.Errorf("artifact changed during read"))
		}
		if err := c.verifyParent(slot); err != nil {
			return nil, err
		}
		if !utf8.Valid(data) {
			return nil, ArtifactFailure("ARTIFACT_MALFORMED", fmt.Errorf("UTF-8 required"))
		}
		if strings.TrimFunc(string(data), unicode.IsSpace) == "" {
			return nil, ArtifactFailure("ARTIFACT_EMPTY", fmt.Errorf("non-whitespace content required"))
		}
		total += len(data)
		if total > MaxArtifactBundleBytes {
			return nil, ArtifactFailure("ARTIFACT_TOO_LARGE", fmt.Errorf("bundle limit"))
		}
		sum := sha256.Sum256(data)
		result = append(result, ArtifactFile{Name: slot.output.Name, Path: slot.output.Path, MediaType: slot.output.MediaType, Content: data, Digest: hex.EncodeToString(sum[:])})
	}
	return result, nil
}

// verifyParent revalidates the pinned topology around the bounded file read.
func (c *ArtifactFiles) verifyParent(slot artifactSlot) error {
	var root unix.Stat_t
	if err := unix.Lstat(c.rootPath, &root); err != nil || root.Dev != c.rootStat.Dev || root.Ino != c.rootStat.Ino {
		return ArtifactFailure("ARTIFACT_CHANGED", fmt.Errorf("workspace root changed"))
	}
	parts := strings.Split(slot.output.Path, "/")
	parent, err := openArtifactDirectoryAt(c.root, parts[:len(parts)-1])
	if err != nil {
		return artifactIO(err)
	}
	var held, current unix.Stat_t
	err = unix.Fstat(slot.parent, &held)
	if err == nil {
		err = unix.Fstat(parent, &current)
	}
	err = errors.Join(err, unix.Close(parent))
	if err != nil || held.Dev != current.Dev || held.Ino != current.Ino {
		return ArtifactFailure("ARTIFACT_CHANGED", errors.Join(fmt.Errorf("artifact directory replaced"), err))
	}
	return nil
}

// openArtifactDirectoryAt walks already-validated components without following links.
func openArtifactDirectoryAt(root int, parts []string) (int, error) {
	parent, err := unix.Dup(root)
	if err != nil {
		return -1, err
	}
	for _, part := range parts {
		next, openErr := unix.Openat(parent, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		closeErr := unix.Close(parent)
		if openErr != nil || closeErr != nil {
			if openErr == nil {
				_ = unix.Close(next)
			}
			return -1, errors.Join(openErr, closeErr)
		}
		parent = next
	}
	return parent, nil
}
