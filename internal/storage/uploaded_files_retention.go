package storage

import (
	"context"
	"fmt"
	"time"
)

// MarkUploadsReferenced records that a post was built from these files, within
// the group that owns them, so the retention job leaves them alone. Ids that
// belong to another group, or that were never recorded, are ignored.
func (r *Repository) MarkUploadsReferenced(ctx context.Context, groupID string, fileIDs []string) error {
	if len(fileIDs) == 0 {
		return nil
	}
	if _, err := r.db.Exec(ctx, `
		UPDATE uploaded_files
		SET referenced_at = now()
		WHERE group_id = $1 AND id = ANY($2) AND referenced_at IS NULL`, groupID, fileIDs); err != nil {
		return fmt.Errorf("mark uploads referenced: %w", err)
	}
	return nil
}

// ListUnreferencedUploadsBefore returns uploads no post was ever built from,
// recorded before cutoff, oldest first. The caller deletes the files from disk
// and then the rows.
func (r *Repository) ListUnreferencedUploadsBefore(ctx context.Context, cutoff time.Time, limit int) ([]UploadedFile, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.Query(ctx, `
		SELECT id, group_id, uploader_id, size_bytes, content_type, storage_path, created_at
		FROM uploaded_files
		WHERE referenced_at IS NULL AND created_at < $1
		ORDER BY created_at
		LIMIT $2`, cutoff, limit)
	if err != nil {
		return nil, fmt.Errorf("list unreferenced uploads: %w", err)
	}
	defer rows.Close()
	files := make([]UploadedFile, 0)
	for rows.Next() {
		var file UploadedFile
		if err := rows.Scan(&file.ID, &file.GroupID, &file.UploaderID, &file.SizeBytes, &file.ContentType, &file.StoragePath, &file.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan unreferenced upload: %w", err)
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

// DeleteUnreferencedUploads removes the given rows, but only while they are
// still unreferenced: a post created since they were listed keeps its file.
func (r *Repository) DeleteUnreferencedUploads(ctx context.Context, fileIDs []string) (int64, error) {
	if len(fileIDs) == 0 {
		return 0, nil
	}
	result, err := r.db.Exec(ctx, `
		DELETE FROM uploaded_files
		WHERE id = ANY($1) AND referenced_at IS NULL`, fileIDs)
	if err != nil {
		return 0, fmt.Errorf("delete unreferenced uploads: %w", err)
	}
	return result.RowsAffected(), nil
}
