package service

import (
	"context"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/storage"
)

const (
	// abandonedUploadAge is how long an upload no post was built from is kept.
	// The app uploads a file and submits the post moments later, so a day is
	// far more than an interrupted attempt needs, and a post held for
	// moderation claims its files before it is ever queued.
	abandonedUploadAge = 24 * time.Hour

	// abandonedUploadBatch bounds one pass. Files are deleted from disk one by
	// one, so a pass stays short even when a lot has piled up; the job runs
	// hourly and picks the rest up next time.
	abandonedUploadBatch = 200
)

// ListAbandonedUploads returns uploads no post ever claimed, old enough to
// reclaim. The caller deletes the files from disk, then calls
// ForgetAbandonedUploads for the ones it managed to remove.
func (s *Service) ListAbandonedUploads(ctx context.Context, now time.Time) ([]storage.UploadedFile, error) {
	return s.repo.ListUnreferencedUploadsBefore(ctx, now.Add(-abandonedUploadAge), abandonedUploadBatch)
}

// ForgetAbandonedUploads removes the records of reclaimed uploads. A file a
// post claimed since it was listed is left alone.
func (s *Service) ForgetAbandonedUploads(ctx context.Context, fileIDs []string) (int64, error) {
	return s.repo.DeleteUnreferencedUploads(ctx, fileIDs)
}

// AbandonedUploadBatchSize is how many uploads one retention pass considers.
func AbandonedUploadBatchSize() int { return abandonedUploadBatch }

// AbandonedUploadAge is how long an unclaimed upload is kept.
func AbandonedUploadAge() time.Duration { return abandonedUploadAge }
