package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// AttachmentDigest binds the existing journal identity to its physical attachment.
// It is shared by the journal creator and independently retained continuity head.
func AttachmentDigest(path, issuer string) (string, error) {
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(struct {
		Path   string `json:"path"`
		Issuer string `json:"issuer_id"`
	}{physical, issuer})
	if err != nil {
		return "", err
	}
	return daemonproto.DispatchRequestDigest(raw)
}

// InitializeAttachmentProvenance runs in the journal creator's transaction.
func InitializeAttachmentProvenance(ctx context.Context, c *sql.Conn, path, issuer string) error {
	digest, err := AttachmentDigest(path, issuer)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `INSERT INTO _dispatch_admission_meta(key,value) VALUES('attachment_format','1'),('attachment_provenance',?)`, digest)
	return err
}

func verifyAttachmentProvenance(ctx context.Context, q rowReader, path, issuer string) (bool, error) {
	var format, digest string
	err := q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='attachment_format'`).Scan(&format)
	if pureMissingRow(err) {
		var count int
		if err = q.QueryRowContext(ctx, `SELECT count(*) FROM _dispatch_admission_meta WHERE key='attachment_provenance'`).Scan(&count); err != nil {
			return false, continuityReadFailure(ctx, err)
		}
		if count != 0 {
			return false, continuityFailure()
		}
		return false, nil
	}
	if err != nil {
		return false, continuityReadFailure(ctx, err)
	}
	if format != "1" {
		return false, continuityFailure()
	}
	if err = q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='attachment_provenance'`).Scan(&digest); err != nil {
		return false, continuityReadFailure(ctx, err)
	}
	expected, err := AttachmentDigest(path, issuer)
	if err != nil || digest != expected {
		return false, continuityFailure()
	}
	return true, nil
}
