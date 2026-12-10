package acceptance

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gitutil"
	"wefthq.dev/weft/plugins/weft-local/internal/textutil"
)

func intervalRange(base, head string) (string, error) {
	for _, id := range []string{base, head} {
		bytes, err := hex.DecodeString(id)
		if err != nil || (len(bytes) != 20 && len(bytes) != 32) || id != strings.ToLower(id) {
			return "", fmt.Errorf("interval requires full commit IDs")
		}
	}
	return base + ".." + head, nil
}

// CollectIntervalPaths reads only the supplied committed interval and fails closed.
func CollectIntervalPaths(ctx context.Context, root, base, head string) ([]string, error) {
	interval, err := intervalRange(base, head)
	if err != nil {
		return nil, err
	}
	out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--name-only", interval, "--")
	if err != nil {
		return nil, err
	}
	paths := map[string]struct{}{}
	collectLines(out, paths)
	result := make([]string, 0, len(paths))
	for p := range paths {
		result = append(result, p)
	}
	sort.Strings(result)
	return result, nil
}

// BuildIntervalDiffSummary supplies the same interval to the optional verifier.
func BuildIntervalDiffSummary(ctx context.Context, root, base, head string) (string, error) {
	interval, err := intervalRange(base, head)
	if err != nil {
		return "", err
	}
	out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--stat", "-U2", interval, "--")
	if err != nil {
		return "", err
	}
	return truncateDiffSummary(out), nil
}

// truncateDiffSummary bounds the verifier blob without splitting a rune.
func truncateDiffSummary(out string) string {
	return textutil.TruncateUTF8(out, maxDiffSummaryBytes)
}
