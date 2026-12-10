package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// --- tmpdir provisioner (fully implemented) ---

// tmpdirProvisioner allocates under the process temp directory, or, when root
// is set, at the one path a lease names under a private allocation root.
type tmpdirProvisioner struct {
	root     string
	rootInfo os.FileInfo
}

const tmpdirAllocationPrefix = "weft-ws-"

var tmpdirLeaseTokenPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// TmpdirAllocationPath is the only composition of a lease's allocation under a
// private tmpdir root. The worker creates exactly this directory and the
// coordinator records it at acquisition, so a run that dies without reporting
// still names its allocation. Worker processes that share a root never collide:
// a queue row's id plus its lease generation names one acquisition, and every
// re-acquisition advances the generation. The name carries a one-way digest of
// that pair, never the lease token itself: the token is private acquisition
// material, and the workspace path is published in run events, logs and the
// operator's recovery list. A digest collision is refused by the exclusive
// create, never shared.
func TmpdirAllocationPath(root string, lease LeaseRef) (string, error) {
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", fmt.Errorf("tmpdir allocation root %q must be an absolute clean path", root)
	}
	if !tmpdirLeaseTokenPattern.MatchString(lease.Token) {
		// The token is private acquisition material; name the failure, not the value.
		return "", errors.New("tmpdir allocation lease token is not a path-safe name")
	}
	generation, err := strconv.ParseInt(lease.Generation, 10, 64)
	if err != nil || generation < 0 || strconv.FormatInt(generation, 10) != lease.Generation {
		return "", fmt.Errorf("tmpdir allocation lease generation %q is not canonical", lease.Generation)
	}
	digest := sha256.Sum256([]byte("weft-tmpdir-allocation\x00" + lease.Token + "\x00" + lease.Generation))
	return filepath.Join(root, tmpdirAllocationPrefix+hex.EncodeToString(digest[:])[:32]+"-g"+lease.Generation), nil
}

// NewPrivateTmpdirProvisioner allocates each bound lease at
// TmpdirAllocationPath under root. The root must already be a real owner-only
// directory; the provisioner never creates or repairs it.
func NewPrivateTmpdirProvisioner(root string) (Provisioner, error) {
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, fmt.Errorf("tmpdir allocation root %q must be an absolute clean path", root)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, fmt.Errorf("tmpdir allocation root %q: %w", root, err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("tmpdir allocation root %q must be a real owner-only directory", root)
	}
	return &tmpdirProvisioner{root: root, rootInfo: info}, nil
}

// VerifiesTeardown opts tmpdir into post-Cleanup existence checks.
// Cleanup is responsible for removing the MkdirTemp root.
func (p *tmpdirProvisioner) VerifiesTeardown() {}

var _ TeardownVerifier = (*tmpdirProvisioner)(nil)

// NewTmpdirProvisioner returns a Provisioner that creates temporary directories.
func NewTmpdirProvisioner() Provisioner {
	return &tmpdirProvisioner{}
}

func (p *tmpdirProvisioner) Provision(ctx context.Context, opts ProvisionOpts) (*Workspace, error) {
	if err := validateTaskID(opts.TaskID); err != nil {
		return nil, err
	}

	id, err := generateID()
	if err != nil {
		return nil, fmt.Errorf("generate workspace id: %w", err)
	}

	dir, err := p.allocate(opts)
	if err != nil {
		return nil, err
	}

	ws := &Workspace{
		ephemeralRoot: true,
		ID:            id,
		Mode:          ModeTmpdir,
		RootDir:       dir,
		TaskID:        opts.TaskID,
	}

	if err := attachTmpdirAllocation(ctx, ws, opts); err != nil {
		return ws, err
	}

	return ws, nil
}

// TmpdirAllocationRoot names the private root a worker registers, or "" for
// the process temp-directory provisioner.
func (p *tmpdirProvisioner) TmpdirAllocationRoot() string { return p.root }

func (p *tmpdirProvisioner) allocate(opts ProvisionOpts) (string, error) {
	if p.root == "" {
		dir, err := os.MkdirTemp("", fmt.Sprintf("%s%s-", tmpdirAllocationPrefix, opts.TaskID))
		if err != nil {
			return "", fmt.Errorf("create temp directory: %w", err)
		}
		return dir, nil
	}
	if opts.Lease == (LeaseRef{}) {
		return "", errors.New("private tmpdir allocation requires a bound lease")
	}
	dir, err := TmpdirAllocationPath(p.root, opts.Lease)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(p.root)
	if err != nil || !os.SameFile(p.rootInfo, info) {
		return "", fmt.Errorf("tmpdir allocation root %q changed after startup", p.root)
	}
	// Exclusive and non-following: an existing entry, including a symlink,
	// is someone else's material and is never entered or reused.
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", fmt.Errorf("create tmpdir allocation: %w", err)
	}
	return dir, nil
}

func (p *tmpdirProvisioner) Cleanup(ctx context.Context, ws *Workspace) error {
	if ws == nil {
		return nil
	}
	if ws.RootDir == "" {
		return nil
	}
	root, err := tmpdirCleanupRoot(ctx, ws)
	if err != nil {
		return err
	}
	// Idempotent: if already removed, no error
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return nil
	}
	if err := os.RemoveAll(root); err != nil {
		return fmt.Errorf("remove workspace %s: %w", ws.ID, err)
	}
	return nil
}
