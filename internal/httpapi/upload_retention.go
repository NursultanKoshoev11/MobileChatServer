package httpapi

import (
	"context"
	"log"
	"time"
)

// uploadRetentionInterval is how often abandoned uploads are reclaimed.
const uploadRetentionInterval = time.Hour

// RunUploadRetention reclaims uploads no post was ever built from: a user who
// picked a photo and then changed their mind used to leave it on disk for
// good. The per-user daily quota bounded how fast that could happen; nothing
// bounded the total.
//
// It lives here rather than in the service because deleting the file needs the
// public file root, which this package owns. Files go first and the records
// after, so a crash in between leaves a record whose file is already gone —
// the next pass removes it — rather than a file nothing remembers.
func (s *Server) RunUploadRetention(ctx context.Context, logger *log.Logger) {
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		files, err := s.svc.ListAbandonedUploads(runCtx, time.Now().UTC())
		if err != nil {
			if ctx.Err() == nil && logger != nil {
				logger.Printf("upload retention failed to list: %v", err)
			}
			return
		}
		if len(files) == 0 {
			return
		}
		s.removeStoredFiles(files)
		ids := make([]string, 0, len(files))
		var bytes int64
		for _, file := range files {
			ids = append(ids, file.ID)
			bytes += file.SizeBytes
		}
		deleted, err := s.svc.ForgetAbandonedUploads(runCtx, ids)
		if err != nil {
			if ctx.Err() == nil && logger != nil {
				logger.Printf("upload retention failed to forget records: %v", err)
			}
			return
		}
		if logger != nil {
			logger.Printf("upload retention reclaimed=%d bytes=%d listed=%d", deleted, bytes, len(files))
		}
	}
	run()
	ticker := time.NewTicker(uploadRetentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
