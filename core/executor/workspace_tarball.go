package executor

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// privateCIDRs contains CIDR ranges that are considered private/internal.
// Requests to hosts resolving to these ranges are blocked by default to
// prevent SSRF attacks against internal services and cloud metadata endpoints.
var privateCIDRs = func() []*net.IPNet {
	cidrs := []string{
		"10.0.0.0/8",     // RFC 1918
		"172.16.0.0/12",  // RFC 1918
		"192.168.0.0/16", // RFC 1918
		"127.0.0.0/8",    // Loopback
		"169.254.0.0/16", // Link-local (includes cloud metadata endpoints)
		"::1/128",        // IPv6 loopback
		"fc00::/7",       // IPv6 ULA
		"fe80::/10",      // IPv6 link-local
	}
	nets := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, ipNet, err := net.ParseCIDR(c)
		if err != nil {
			panic("invalid private CIDR: " + c)
		}
		nets = append(nets, ipNet)
	}
	return nets
}()

// isPrivateIP reports whether ip falls within any private CIDR range.
func isPrivateIP(ip net.IP) bool {
	for _, cidr := range privateCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateTarballURI checks that a tarball URI is safe to fetch.
// It enforces HTTPS-only, rejects hostnames resolving to private CIDRs,
// and checks the SecurityPolicy allowlist. If policy is nil, a default
// policy (AllowNetwork=false) is used, which rejects all fetches.
func ValidateTarballURI(uri string, policy *SecurityPolicy) error {
	if uri == "" {
		return errors.New("tarball URI is empty")
	}

	// Use default (deny-all) policy if none provided.
	if policy == nil {
		dp := DefaultSecurityPolicy()
		policy = &dp
	}

	// Network access must be explicitly enabled.
	if !policy.AllowNetwork {
		return fmt.Errorf("tarball fetch denied: network access is disabled by security policy")
	}

	// Parse and validate scheme.
	parsed, err := url.Parse(uri)
	if err != nil {
		return fmt.Errorf("invalid tarball URI: %w", err)
	}
	if parsed.Scheme != "https" {
		return fmt.Errorf("tarball URI scheme %q is not allowed: only https is permitted", parsed.Scheme)
	}

	// Extract hostname (without port).
	host := parsed.Hostname()
	if host == "" {
		return errors.New("tarball URI has no hostname")
	}

	// Check SecurityPolicy allowlist.
	if !policy.EgressAllowed(host) {
		return fmt.Errorf("tarball fetch to host %q denied: not in egress allowlist", host)
	}

	// Resolve hostname and check all IPs against private CIDRs.
	// If the host is already an IP literal, parse it directly.
	if ip := net.ParseIP(host); ip != nil {
		if isPrivateIP(ip) {
			return fmt.Errorf("tarball fetch to %s denied: resolves to private IP address", host)
		}
		return nil
	}

	ips, err := net.LookupHost(host)
	if err != nil {
		return fmt.Errorf("DNS resolution failed for %s: %w", host, err)
	}
	for _, ipStr := range ips {
		ip := net.ParseIP(ipStr)
		if ip != nil && isPrivateIP(ip) {
			return fmt.Errorf("tarball fetch to %s denied: resolves to private IP address %s", host, ipStr)
		}
	}

	return nil
}

type tarballProvisioner struct {
	policy SecurityPolicy
	// populate is an internal dependency seam; URI admission still precedes it.
	populate func(context.Context, string, string) error
}

// VerifiesTeardown opts tarball into post-Cleanup existence checks.
// Cleanup is responsible for removing the extract directory.
func (p *tarballProvisioner) VerifiesTeardown() {}

var _ TeardownVerifier = (*tarballProvisioner)(nil)

// NewTarballProvisioner returns a Provisioner for tarball mode with the
// given SecurityPolicy. The policy is checked before any outbound fetch.
func NewTarballProvisioner(policy SecurityPolicy) Provisioner {
	return &tarballProvisioner{policy: policy}
}

func (p *tarballProvisioner) Provision(ctx context.Context, opts ProvisionOpts) (*Workspace, error) {
	if err := validateTaskID(opts.TaskID); err != nil {
		return nil, err
	}
	if opts.WorkspaceURI == "" {
		return nil, errors.New("tarball mode requires WorkspaceURI")
	}

	// Validate URI against SecurityPolicy before any outbound fetch.
	if err := ValidateTarballURI(opts.WorkspaceURI, &p.policy); err != nil {
		return nil, fmt.Errorf("tarball URI validation failed: %w", err)
	}

	id, err := generateID()
	if err != nil {
		return nil, fmt.Errorf("generate workspace id: %w", err)
	}

	dir, err := os.MkdirTemp("", fmt.Sprintf("weft-tb-%s-", opts.TaskID))
	if err != nil {
		return nil, fmt.Errorf("create temp directory: %w", err)
	}

	populate := p.populate
	if populate == nil {
		populate = downloadAndExtractTarball
	}
	if err := populate(ctx, opts.WorkspaceURI, dir); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("download workspace tarball: %w", err)
	}

	return &Workspace{
		ephemeralRoot: true,
		ID:            id,
		Mode:          ModeTarball,
		RootDir:       dir,
		TaskID:        opts.TaskID,
	}, nil
}

func (p *tarballProvisioner) Cleanup(_ context.Context, ws *Workspace) error {
	if ws == nil || ws.RootDir == "" {
		return nil
	}
	if _, err := os.Stat(ws.RootDir); os.IsNotExist(err) {
		return nil
	}
	return os.RemoveAll(ws.RootDir)
}

// ssrfSafeClient returns an http.Client whose DialContext validates every
// resolved IP against privateCIDRs before connecting. This eliminates the
// DNS TOCTOU window between ValidateTarballURI (which checks DNS at
// validation time) and the actual HTTP request (which would re-resolve DNS).
func ssrfSafeClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("split host/port: %w", err)
			}

			// Resolve the hostname to IPs.
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", host, err)
			}

			// Check every resolved IP against private CIDRs.
			for _, ipAddr := range ips {
				if isPrivateIP(ipAddr.IP) {
					return nil, fmt.Errorf("connection to %s denied: resolves to private IP %s", host, ipAddr.IP)
				}
			}

			// Connect to the first safe IP directly, bypassing further DNS
			// resolution by the dialer. This ensures the IP we validated is
			// the IP we connect to.
			for _, ipAddr := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if err == nil {
					return conn, nil
				}
			}
			return nil, fmt.Errorf("all resolved IPs for %s failed to connect", host)
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
}

// maxTarExtractSize is the maximum total bytes that SafeTarExtract will write.
// Prevents decompression bombs. 1 GB is generous for workspace tarballs.
const maxTarExtractSize = 1 << 30 // 1 GB

// downloadAndExtractTarball fetches a .tar.gz from url and extracts into dir.
func downloadAndExtractTarball(ctx context.Context, url, dir string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	client := ssrfSafeClient(5 * time.Minute)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned status %d", resp.StatusCode)
	}

	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer func() { _ = gz.Close() }()

	if err := SafeTarExtract(gz, dir); err != nil {
		return fmt.Errorf("tar extract: %w", err)
	}
	return nil
}

// SafeTarExtract reads a tar stream from r and extracts entries into destDir,
// validating every entry to prevent path traversal, absolute path writes,
// and symlink escapes. It rejects:
//   - Paths containing ".." components after cleaning
//   - Absolute paths
//   - Paths that resolve outside destDir (including via symlinks)
//   - Symlinks targeting locations outside destDir
//   - Hardlinks targeting locations outside destDir
//   - Total extracted size exceeding maxTarExtractSize (1 GB)
//
// Device files, FIFOs, and other special entries are silently skipped.
func SafeTarExtract(r io.Reader, destDir string) error {
	// Resolve destDir to an absolute, symlink-free path for prefix checks.
	absDestDir, err := filepath.Abs(destDir)
	if err != nil {
		return fmt.Errorf("resolve dest dir: %w", err)
	}
	absDestDir, err = filepath.EvalSymlinks(absDestDir)
	if err != nil {
		return fmt.Errorf("eval symlinks on dest dir: %w", err)
	}
	prefix := filepath.Clean(absDestDir) + string(filepath.Separator)

	tr := tar.NewReader(r)
	var totalSize int64

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}

		// Validate and clean the entry path.
		cleanName := filepath.Clean(hdr.Name)
		if err := validateTarEntryPath(cleanName, absDestDir, prefix); err != nil {
			return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
		}

		target := filepath.Join(absDestDir, cleanName)

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := verifyParentInsideWorkspace(target, absDestDir, prefix); err != nil {
				return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
			}
			if err := os.MkdirAll(target, hdr.FileInfo().Mode().Perm()); err != nil {
				return fmt.Errorf("create directory %q: %w", cleanName, err)
			}

		case tar.TypeReg:
			totalSize += hdr.Size
			if totalSize > maxTarExtractSize {
				return fmt.Errorf("tar archive exceeds maximum extraction size (%d bytes)", maxTarExtractSize)
			}
			if err := extractRegularFile(tr, target, hdr, absDestDir, prefix); err != nil {
				return err
			}

		case tar.TypeSymlink:
			realParent, err := resolveParentInsideWorkspace(target, absDestDir, prefix)
			if err != nil {
				return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
			}
			if err := validateSymlinkTarget(hdr.Linkname, realParent, absDestDir, prefix); err != nil {
				return fmt.Errorf("unsafe symlink %q -> %q: %w", hdr.Name, hdr.Linkname, err)
			}
			// Create the parent directory when an archive relies on implicit
			// parent creation (no explicit dir entry), mirroring the regular-file
			// path. The parent was already verified above, but re-verify after
			// MkdirAll to preserve the verify -> MkdirAll -> verify pattern: the
			// newly materialized directories must also resolve inside the
			// workspace before the link is created.
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("create parent for %q: %w", hdr.Name, err)
			}
			if err := verifyParentInsideWorkspace(target, absDestDir, prefix); err != nil {
				return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
			}
			// Remove existing file/symlink at target to avoid EEXIST.
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return fmt.Errorf("create symlink %q: %w", cleanName, err)
			}

		case tar.TypeLink:
			// Hardlink: validate the link target path.
			linkClean := filepath.Clean(hdr.Linkname)
			if err := validateTarEntryPath(linkClean, absDestDir, prefix); err != nil {
				return fmt.Errorf("unsafe hardlink %q -> %q: %w", hdr.Name, hdr.Linkname, err)
			}
			if err := verifyParentInsideWorkspace(target, absDestDir, prefix); err != nil {
				return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
			}
			linkTarget := filepath.Join(absDestDir, linkClean)
			// Resolve symlinks on the hardlink target to detect escapes
			// through symlink chains (e.g., target is a symlink pointing
			// outside the workspace).
			resolvedTarget, err := filepath.EvalSymlinks(linkTarget)
			if err != nil {
				// Fail closed: a hardlink whose target cannot be resolved is
				// rejected, matching the symlink and regular-file paths.
				return fmt.Errorf("unsafe hardlink %q -> %q: %w", hdr.Name, hdr.Linkname, err)
			}
			if !pathInsideWorkspace(resolvedTarget, absDestDir, prefix) {
				// Fail closed: a hardlink whose target resolves outside the
				// workspace is rejected, matching the symlink and regular-file
				// paths.
				return fmt.Errorf("unsafe hardlink %q -> %q: resolved target %q escapes workspace",
					hdr.Name, hdr.Linkname, resolvedTarget)
			}
			// Create the parent directory when an archive relies on implicit
			// parent creation (no explicit dir entry), mirroring the regular-file
			// path. The parent was already verified above, but re-verify after
			// MkdirAll to preserve the verify -> MkdirAll -> verify pattern: the
			// newly materialized directories must also resolve inside the
			// workspace before the link is created.
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("create parent for %q: %w", hdr.Name, err)
			}
			if err := verifyParentInsideWorkspace(target, absDestDir, prefix); err != nil {
				return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
			}
			// Remove existing file/symlink at target to avoid EEXIST. The
			// earlier verifyParentInsideWorkspace (before the link-target
			// resolution) already confirmed the parent is inside the workspace,
			// and os.Remove of the leaf cannot change the parent's resolved
			// path, so no additional post-Remove re-verify is needed.
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				return fmt.Errorf("create hardlink %q: %w", cleanName, err)
			}

		default:
			// Skip device files, FIFOs, char devices, block devices, etc.
			// These have no legitimate use in workspace tarballs.
			continue
		}
	}

	return nil
}

// validateTarEntryPath checks that a cleaned tar entry name is safe.
func validateTarEntryPath(cleanName, absDestDir, prefix string) error {
	// Reject absolute paths.
	if filepath.IsAbs(cleanName) {
		return errors.New("absolute path not allowed")
	}
	// Reject paths with ".." components.
	if cleanName == ".." || strings.HasPrefix(cleanName, ".."+string(filepath.Separator)) ||
		strings.Contains(cleanName, string(filepath.Separator)+".."+string(filepath.Separator)) ||
		strings.HasSuffix(cleanName, string(filepath.Separator)+"..") {
		return errors.New("path traversal not allowed")
	}
	// Final resolved path must be inside destDir.
	resolved := filepath.Join(absDestDir, cleanName)
	if !pathInsideWorkspace(resolved, absDestDir, prefix) {
		return errors.New("path escapes workspace")
	}
	return nil
}

// validateSymlinkTarget checks that a symlink's resolved target stays within
// the workspace. Relative targets are resolved from the real parent directory
// where the symlink will be created, not the lexical path from the tar header.
func validateSymlinkTarget(linkname, realParentDir, absDestDir, prefix string) error {
	var resolved string
	if filepath.IsAbs(linkname) {
		resolved = filepath.Clean(linkname)
	} else {
		resolved = filepath.Clean(filepath.Join(realParentDir, linkname))
	}
	if !pathInsideWorkspace(resolved, absDestDir, prefix) {
		return errors.New("symlink target escapes workspace")
	}
	return nil
}

// verifyParentInsideWorkspace resolves the parent directory of target through
// symlinks and verifies it remains inside the workspace. This prevents
// multi-step symlink escape attacks.
func verifyParentInsideWorkspace(target, absDestDir, prefix string) error {
	_, err := resolveParentInsideWorkspace(target, absDestDir, prefix)
	return err
}

func resolveParentInsideWorkspace(target, absDestDir, prefix string) (string, error) {
	parentDir := filepath.Dir(target)
	existing := filepath.Clean(parentDir)
	var missing []string

	for {
		_, err := os.Lstat(existing)
		if err == nil {
			realExisting, err := filepath.EvalSymlinks(existing)
			if err != nil {
				return "", fmt.Errorf("resolve parent %q: %w", existing, err)
			}
			realExisting = filepath.Clean(realExisting)
			if !pathInsideWorkspace(realExisting, absDestDir, prefix) {
				return "", fmt.Errorf("resolved parent %q escapes workspace", realExisting)
			}

			realParent := realExisting
			for i := len(missing) - 1; i >= 0; i-- {
				realParent = filepath.Join(realParent, missing[i])
			}
			realParent = filepath.Clean(realParent)
			if !pathInsideWorkspace(realParent, absDestDir, prefix) {
				return "", fmt.Errorf("resolved parent %q escapes workspace", realParent)
			}
			return realParent, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("stat parent %q: %w", existing, err)
		}

		if existing == absDestDir {
			return "", fmt.Errorf("parent %q does not exist", parentDir)
		}
		next := filepath.Dir(existing)
		if next == existing {
			return "", fmt.Errorf("no existing parent for %q", parentDir)
		}
		missing = append(missing, filepath.Base(existing))
		existing = next
	}
}

func pathInsideWorkspace(path, absDestDir, prefix string) bool {
	cleanPath := filepath.Clean(path)
	return cleanPath == absDestDir || strings.HasPrefix(cleanPath, prefix)
}

// extractRegularFile writes a tar entry's contents to the filesystem.
func extractRegularFile(tr *tar.Reader, target string, hdr *tar.Header, absDestDir, prefix string) error {
	if err := verifyParentInsideWorkspace(target, absDestDir, prefix); err != nil {
		return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
	}

	// Ensure parent directory exists.
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("create parent for %q: %w", hdr.Name, err)
	}
	if err := verifyParentInsideWorkspace(target, absDestDir, prefix); err != nil {
		return fmt.Errorf("unsafe tar entry %q: %w", hdr.Name, err)
	}

	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, hdr.FileInfo().Mode().Perm())
	if err != nil {
		return fmt.Errorf("create file %q: %w", hdr.Name, err)
	}
	defer func() { _ = f.Close() }()

	// Use LimitReader as defense-in-depth against size mismatches.
	if _, err := io.Copy(f, io.LimitReader(tr, hdr.Size+1)); err != nil {
		return fmt.Errorf("write file %q: %w", hdr.Name, err)
	}
	return f.Close()
}
