package designapproval

import (
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// ArtifactRevision pins the stored row, including the status change applied
// by approval. The structural review has a different timestamp.
func ArtifactRevision(d *model.Design) string {
	return executor.ArtifactDigest([]string{d.ID, timefmt.Format(d.UpdatedAt), d.Content, d.Author, d.Status})
}
