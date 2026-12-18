package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/EvgeniyAleksandrov/smart-assistant/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type UploadStore struct {
	pool *pgxpool.Pool
}

func NewUploadStore(pool *pgxpool.Pool) *UploadStore {
	return &UploadStore{pool: pool}
}

func (s *UploadStore) CreateUpload(ctx context.Context, session domain.UploadSession) (domain.UploadSession, error) {
	existing, err := s.uploadByKey(ctx, session.OwnerID, session.IdempotencyKey)
	if err == nil {
		return matchingUpload(existing, session)
	}
	if !errors.Is(err, domain.ErrUploadNotFound) {
		return domain.UploadSession{}, err
	}
	created, err := scanUpload(s.pool.QueryRow(ctx,
		`INSERT INTO upload_sessions (
			owner_id, idempotency_key, file_name, file_size, part_size, part_count,
			checksum_sha256, status, expires_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+uploadColumns,
		session.OwnerID,
		session.IdempotencyKey,
		session.FileName,
		session.FileSize,
		session.PartSize,
		session.PartCount,
		session.ChecksumSHA256,
		session.Status,
		session.ExpiresAt,
		session.CreatedAt,
		session.UpdatedAt,
	))
	if err == nil {
		return created, nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return domain.UploadSession{}, fmt.Errorf("insert upload session: %w", err)
	}
	existing, lookupErr := s.uploadByKey(ctx, session.OwnerID, session.IdempotencyKey)
	if lookupErr != nil {
		return domain.UploadSession{}, errors.Join(err, lookupErr)
	}
	return matchingUpload(existing, session)
}

func (s *UploadStore) UploadByID(ctx context.Context, ownerID, uploadID int64) (domain.UploadSession, error) {
	session, err := scanUpload(s.pool.QueryRow(ctx,
		"SELECT "+uploadColumns+" FROM upload_sessions WHERE id = $1 AND owner_id = $2",
		uploadID,
		ownerID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UploadSession{}, domain.ErrUploadNotFound
	}
	if err != nil {
		return domain.UploadSession{}, fmt.Errorf("query upload session: %w", err)
	}
	return session, nil
}

func (s *UploadStore) PartByNumber(ctx context.Context, ownerID, uploadID int64, partNumber int) (domain.UploadPart, error) {
	var part domain.UploadPart
	err := s.pool.QueryRow(ctx,
		`SELECT p.upload_id, p.part_number, p.size, p.checksum_sha256, p.path, p.created_at
		FROM upload_parts p
		JOIN upload_sessions u ON u.id = p.upload_id
		WHERE p.upload_id = $1 AND p.part_number = $2 AND u.owner_id = $3`,
		uploadID,
		partNumber,
		ownerID,
	).Scan(&part.UploadID, &part.PartNumber, &part.Size, &part.ChecksumSHA256, &part.Path, &part.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UploadPart{}, domain.ErrUploadNotFound
	}
	if err != nil {
		return domain.UploadPart{}, fmt.Errorf("query upload part: %w", err)
	}
	return part, nil
}

func (s *UploadStore) SavePart(ctx context.Context, ownerID int64, part domain.UploadPart) (domain.UploadPart, bool, error) {
	if _, err := s.UploadByID(ctx, ownerID, part.UploadID); err != nil {
		return domain.UploadPart{}, false, err
	}
	err := s.pool.QueryRow(ctx,
		`INSERT INTO upload_parts (upload_id, part_number, size, checksum_sha256, path, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (upload_id, part_number) DO NOTHING
		RETURNING upload_id, part_number, size, checksum_sha256, path, created_at`,
		part.UploadID,
		part.PartNumber,
		part.Size,
		part.ChecksumSHA256,
		part.Path,
		part.CreatedAt,
	).Scan(&part.UploadID, &part.PartNumber, &part.Size, &part.ChecksumSHA256, &part.Path, &part.CreatedAt)
	if err == nil {
		return part, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.UploadPart{}, false, fmt.Errorf("insert upload part: %w", err)
	}
	existing, err := s.PartByNumber(ctx, ownerID, part.UploadID, part.PartNumber)
	if err != nil {
		return domain.UploadPart{}, false, fmt.Errorf("find conflicting upload part: %w", err)
	}
	if !bytes.Equal(existing.ChecksumSHA256, part.ChecksumSHA256) {
		return domain.UploadPart{}, false, domain.ErrUploadConflict
	}
	return existing, false, nil
}

const uploadColumns = "id, owner_id, idempotency_key, file_name, file_size, part_size, part_count, checksum_sha256, status, completion_key, expires_at, created_at, updated_at, completed_at"

func scanUpload(row pgx.Row) (domain.UploadSession, error) {
	var session domain.UploadSession
	err := row.Scan(
		&session.ID,
		&session.OwnerID,
		&session.IdempotencyKey,
		&session.FileName,
		&session.FileSize,
		&session.PartSize,
		&session.PartCount,
		&session.ChecksumSHA256,
		&session.Status,
		&session.CompletionKey,
		&session.ExpiresAt,
		&session.CreatedAt,
		&session.UpdatedAt,
		&session.CompletedAt,
	)
	return session, err
}

func (s *UploadStore) uploadByKey(ctx context.Context, ownerID int64, key string) (domain.UploadSession, error) {
	session, err := scanUpload(s.pool.QueryRow(ctx,
		"SELECT "+uploadColumns+" FROM upload_sessions WHERE owner_id = $1 AND idempotency_key = $2",
		ownerID,
		key,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UploadSession{}, domain.ErrUploadNotFound
	}
	if err != nil {
		return domain.UploadSession{}, fmt.Errorf("query upload by idempotency key: %w", err)
	}
	return session, nil
}

func matchingUpload(existing, requested domain.UploadSession) (domain.UploadSession, error) {
	if existing.OwnerID != requested.OwnerID ||
		existing.IdempotencyKey != requested.IdempotencyKey ||
		existing.FileName != requested.FileName ||
		existing.FileSize != requested.FileSize ||
		existing.PartSize != requested.PartSize ||
		existing.PartCount != requested.PartCount ||
		!bytes.Equal(existing.ChecksumSHA256, requested.ChecksumSHA256) {
		return domain.UploadSession{}, domain.ErrUploadConflict
	}
	return existing, nil
}

func (s *UploadStore) ListParts(ctx context.Context, ownerID, uploadID int64) ([]domain.UploadPart, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT p.upload_id, p.part_number, p.size, p.checksum_sha256, p.path, p.created_at
		FROM upload_parts p
		JOIN upload_sessions u ON u.id = p.upload_id
		WHERE p.upload_id = $1 AND u.owner_id = $2
		ORDER BY p.part_number`,
		uploadID,
		ownerID,
	)
	if err != nil {
		return nil, fmt.Errorf("query upload parts: %w", err)
	}
	defer rows.Close()
	parts := make([]domain.UploadPart, 0)
	for rows.Next() {
		var part domain.UploadPart
		if err := rows.Scan(&part.UploadID, &part.PartNumber, &part.Size, &part.ChecksumSHA256, &part.Path, &part.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan upload part: %w", err)
		}
		parts = append(parts, part)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate upload parts: %w", err)
	}
	return parts, nil
}
