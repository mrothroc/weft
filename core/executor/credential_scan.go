package executor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// maxScanFileSize is the threshold (10 MB) above which credential scanning
// logs a debug warning. Files are still scanned (streaming approach is
// efficient) but the log helps identify unexpectedly large workspaces.
const maxScanFileSize = 10 * 1024 * 1024

const (
	binarySniffSize         = 512
	binaryControlThreshold  = 0.30
	utf16NullTextThreshold  = 0.25
	utf16NullOtherThreshold = 0.10
)

// errLeakFound is a sentinel used to stop the WalkDir early once a credential
// leak has been confirmed in at least one file.
var errLeakFound = errors.New("credential leak found")

func credentialPatterns(credential string) [][]byte {
	patterns := [][]byte{[]byte(credential)}
	runes := utf16.Encode([]rune(credential))
	if len(runes) == 0 {
		return patterns
	}

	le := make([]byte, 0, len(runes)*2)
	be := make([]byte, 0, len(runes)*2)
	for _, r := range runes {
		le = append(le, byte(r), byte(r>>8))
		be = append(be, byte(r>>8), byte(r))
	}
	patterns = append(patterns, le, be)
	return patterns
}

func likelyUTF16Text(sample []byte) bool {
	if len(sample) < 4 {
		return false
	}
	if bytes.HasPrefix(sample, []byte{0xFF, 0xFE}) || bytes.HasPrefix(sample, []byte{0xFE, 0xFF}) {
		return true
	}

	var evenNulls, oddNulls, evenTotal, oddTotal int
	for i, b := range sample {
		if i%2 == 0 {
			evenTotal++
			if b == 0 {
				evenNulls++
			}
			continue
		}
		oddTotal++
		if b == 0 {
			oddNulls++
		}
	}

	if evenTotal == 0 || oddTotal == 0 {
		return false
	}
	evenRatio := float64(evenNulls) / float64(evenTotal)
	oddRatio := float64(oddNulls) / float64(oddTotal)
	return (oddRatio >= utf16NullTextThreshold && evenRatio <= utf16NullOtherThreshold) ||
		(evenRatio >= utf16NullTextThreshold && oddRatio <= utf16NullOtherThreshold)
}

func likelyTextContentType(contentType string) bool {
	if strings.HasPrefix(contentType, "text/") {
		return true
	}
	switch contentType {
	case "application/json", "application/xml", "application/javascript":
		return true
	}
	return strings.HasSuffix(contentType, "+json") || strings.HasSuffix(contentType, "+xml")
}

func likelyBinaryContent(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}
	if likelyUTF16Text(sample) {
		return false
	}

	contentType := http.DetectContentType(sample)
	if likelyTextContentType(contentType) {
		return false
	}

	nonPrintable := 0
	for _, b := range sample {
		if b == 0 {
			nonPrintable++
			continue
		}
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' && b != '\f' {
			nonPrintable++
		}
	}
	if float64(nonPrintable)/float64(len(sample)) > binaryControlThreshold {
		return true
	}

	return !utf8.Valid(sample)
}

// VerifyNoCredentials walks the workspace directory and checks that none of the
// given credential values appear in any file contents. Returns nil if the
// directory does not exist or no credentials are found.
//
// Performance note: the nested loop (for each chunk x for each credential) is
// O(chunks * credentials). An Aho-Corasick automaton would reduce this to a
// single pass per chunk, but the typical credential count is <10 so the nested
// loop is simpler and fast enough in practice.
//
// Files are scanned in streaming 64KB chunks to avoid loading entire files into memory.
func VerifyNoCredentials(workspaceDir string, credentialValues []string) error {
	if workspaceDir == "" {
		return errors.New("workspace directory path is empty")
	}

	// Filter out empty credential values before walking.
	filtered := make([]string, 0, len(credentialValues))
	for _, v := range credentialValues {
		if v != "" {
			filtered = append(filtered, v)
		}
	}
	if len(filtered) == 0 {
		return nil
	}

	// If directory is already gone, nothing to check.
	if _, err := os.Stat(workspaceDir); os.IsNotExist(err) {
		return nil
	}

	// Convert credential strings to search patterns once, including UTF-16
	// byte sequences so text files in UTF-16 are still inspected.
	var credPatterns [][]byte
	for _, c := range filtered {
		credPatterns = append(credPatterns, credentialPatterns(c)...)
	}

	// Pre-compute the overlap size for credential scanning (longest credential - 1).
	// This is constant across all files, so compute once outside the walk.
	maxCredLen := 0
	for _, c := range credPatterns {
		if len(c) > maxCredLen {
			maxCredLen = len(c)
		}
	}
	overlap := maxCredLen - 1
	if overlap < 0 {
		overlap = 0
	}

	// leakedFile stores the first file where a credential was found. The walk
	// stops immediately on first match (via errLeakFound) since the only
	// consumer needs to know whether any leak exists, not enumerate all of them.
	var leakedFile string

	err := filepath.WalkDir(workspaceDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Skip .git directories and other VCS metadata.
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == ".venv" {
				return filepath.SkipDir
			}
			return nil
		}
		// Skip non-regular files (symlinks, devices) to prevent DoS via
		// symlinks to infinite streams like /dev/zero.
		if !d.Type().IsRegular() {
			return nil
		}
		// Skip binary files. Fast path: known binary extensions.
		switch filepath.Ext(path) {
		case ".png", ".jpg", ".jpeg", ".gif", ".ico", ".woff", ".woff2",
			".ttf", ".eot", ".pdf", ".zip", ".tar", ".gz", ".bz2",
			".exe", ".dll", ".so", ".dylib", ".a", ".o":
			return nil
		}
		// Warn about large files but still scan them — the streaming
		// approach (64KB chunks with overlap) handles large files efficiently
		// without loading them into memory.
		if info, statErr := d.Info(); statErr == nil && info.Size() > maxScanFileSize {
			slog.Debug("scanning large file for credentials",
				"path", path, "size", info.Size())
		}

		// Open the file once for both binary detection and credential scanning.
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("open %s: %w", path, err)
		}
		defer f.Close()

		// Pre-allocate a single combined buffer: overlap prefix + read area.
		// This eliminates per-iteration allocations from append/make.
		const readSize = 64 * 1024
		combined := make([]byte, overlap+readSize)
		carryLen := 0 // bytes of carry data at start of combined

		// First read doubles as binary detection. Inspect a representative
		// sample before scanning the remainder of the file.
		firstChunk := true

		for {
			n, readErr := f.Read(combined[carryLen:])
			if n == 0 && readErr != nil {
				if readErr != io.EOF {
					return fmt.Errorf("read %s: %w", path, readErr)
				}
				break
			}

			chunk := combined[:carryLen+n]

			// Scan the combined buffer (carry prefix + new data).
			for _, cred := range credPatterns {
				if bytes.Contains(chunk, cred) {
					rel, _ := filepath.Rel(workspaceDir, path)
					leakedFile = rel
					return errLeakFound
				}
			}

			if firstChunk {
				firstChunk = false
				sniffLen := binarySniffSize
				if len(chunk) < sniffLen {
					sniffLen = len(chunk)
				}
				if likelyBinaryContent(chunk[:sniffLen]) {
					return nil // binary file, skip
				}
			}

			// Shift the tail of this chunk to the start for next iteration's overlap.
			if overlap > 0 {
				if len(chunk) > overlap {
					copy(combined[:overlap], chunk[len(chunk)-overlap:])
					carryLen = overlap
				} else {
					// Chunk smaller than overlap — keep all of it as carry.
					copy(combined[:len(chunk)], chunk)
					carryLen = len(chunk)
				}
			} else {
				carryLen = 0
			}

			if readErr == io.EOF {
				break
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errLeakFound) {
		return fmt.Errorf("walk workspace: %w", err)
	}

	if leakedFile != "" {
		return fmt.Errorf("credential leak detected: credential value found in %s", leakedFile)
	}
	return nil
}
