package service

import (
	"context"
	"log"
	"time"
)

const (
	// refreshTokenRetention is how long a refresh token row is kept after it
	// stopped being usable. It must stay far past refreshRotationGrace, so
	// deleting rows can never shorten the time a client has to recover a lost
	// response; a day also leaves the reuse log something to correlate against.
	//
	// Nothing deleted these rows before. Each refresh writes one and the app
	// refreshes every four minutes while it is open, so the table only grew —
	// a few hundred rows per device per day, kept for as long as the database
	// lived, on a host with 498 MiB of memory.
	refreshTokenRetention = 24 * time.Hour

	refreshTokenRetentionInterval = time.Hour

	// refreshTokenRetentionBatches bounds one run. At 5000 rows per batch this
	// clears 250 000 rows an hour, far more than the table can gain, while
	// keeping each statement short.
	refreshTokenRetentionBatches = 50
)

// PurgeSpentRefreshTokens deletes refresh tokens that stopped being usable
// more than refreshTokenRetention ago.
func (s *Service) PurgeSpentRefreshTokens(ctx context.Context, now time.Time) (int64, error) {
	return s.repo.DeleteSpentRefreshTokensBefore(ctx, now.Add(-refreshTokenRetention), refreshTokenRetentionBatches)
}

// RunRefreshTokenRetention purges spent refresh tokens at start-up and then
// hourly until ctx is cancelled.
func (s *Service) RunRefreshTokenRetention(ctx context.Context, logger *log.Logger) {
	run := func() {
		runCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		deleted, err := s.PurgeSpentRefreshTokens(runCtx, time.Now().UTC())
		if err != nil {
			if ctx.Err() == nil && logger != nil {
				logger.Printf("refresh token retention failed: %v", err)
			}
			return
		}
		if deleted > 0 && logger != nil {
			logger.Printf("refresh token retention deleted=%d older_than=%s", deleted, refreshTokenRetention)
		}
	}
	run()
	ticker := time.NewTicker(refreshTokenRetentionInterval)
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
