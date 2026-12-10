package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.InterchangeImportStore = (*SQLiteStore)(nil)
var _ storage.InterchangeImportStore = (*txStore)(nil)

func scanInterchangeImport(s scanner) (model.InterchangeImport, error) {
	var imp model.InterchangeImport
	var createdAt string
	if err := s.Scan(
		&imp.EnvelopeSHA256,
		&imp.FormatVersion,
		&imp.ImportedCount,
		&imp.CountsJSON,
		&imp.SourceMapJSON,
		&createdAt,
	); err != nil {
		return model.InterchangeImport{}, err
	}
	created, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return model.InterchangeImport{}, fmt.Errorf("parsing created_at %q: %w", createdAt, err)
	}
	imp.CreatedAt = created
	return imp, nil
}

func getInterchangeImport(ctx context.Context, q querier, envelopeSHA256 string) (*model.InterchangeImport, error) {
	row := q.QueryRowContext(ctx,
		`SELECT envelope_sha256, format_version, imported_count, counts_json, source_map_json, created_at
		 FROM interchange_imports WHERE envelope_sha256 = ?`,
		envelopeSHA256,
	)
	imp, err := scanInterchangeImport(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("get interchange import %q: %w", envelopeSHA256, err)
	}
	return &imp, nil
}

func createInterchangeImport(ctx context.Context, q querier, p model.CreateInterchangeImport) (*model.InterchangeImport, error) {
	now := formatTime(time.Now())
	if _, err := q.ExecContext(ctx,
		`INSERT INTO interchange_imports
			(envelope_sha256, format_version, imported_count, counts_json, source_map_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		p.EnvelopeSHA256,
		p.FormatVersion,
		p.ImportedCount,
		p.CountsJSON,
		p.SourceMapJSON,
		now,
	); err != nil {
		return nil, fmt.Errorf("create interchange import %q: %w", p.EnvelopeSHA256, err)
	}
	return getInterchangeImport(ctx, q, p.EnvelopeSHA256)
}

func (s *SQLiteStore) GetInterchangeImport(ctx context.Context, envelopeSHA256 string) (*model.InterchangeImport, error) {
	return getInterchangeImport(ctx, s.db, envelopeSHA256)
}

func (s *SQLiteStore) CreateInterchangeImport(ctx context.Context, p model.CreateInterchangeImport) (*model.InterchangeImport, error) {
	return createInterchangeImport(ctx, s.db, p)
}

func (t *txStore) GetInterchangeImport(ctx context.Context, envelopeSHA256 string) (*model.InterchangeImport, error) {
	return getInterchangeImport(ctx, t.tx, envelopeSHA256)
}

func (t *txStore) CreateInterchangeImport(ctx context.Context, p model.CreateInterchangeImport) (*model.InterchangeImport, error) {
	return createInterchangeImport(ctx, t.tx, p)
}
