package storage

import (
	"context"
	"fmt"
	"time"
)

// refreshTokenDeleteBatch bounds one delete statement, so the job never holds
// a long lock on refresh_tokens however far behind it has fallen.
const refreshTokenDeleteBatch = 5000

// DeleteSpentRefreshTokensBefore removes refresh tokens that can no longer be
// used: expired, revoked by a logout, or rotated away. A row qualifies only
// once the relevant timestamp is older than cutoff, which callers set well
// past the rotation grace window so deleting rows can never shorten the time a
// client has to recover a lost response.
//
// It deletes in batches and returns how many rows went, repeating until the
// table is clean or maxBatches have run.
func (r *Repository) DeleteSpentRefreshTokensBefore(ctx context.Context, cutoff time.Time, maxBatches int) (int64, error) {
	if maxBatches <= 0 {
		maxBatches = 1
	}
	var deleted int64
	for i := 0; i < maxBatches; i++ {
		result, err := r.db.Exec(ctx, `
			DELETE FROM refresh_tokens
			WHERE id IN (
				SELECT id FROM refresh_tokens
				WHERE expires_at < $1
				   OR revoked_at < $1
				   OR replaced_at < $1
				LIMIT $2
			)`, cutoff, refreshTokenDeleteBatch)
		if err != nil {
			return deleted, fmt.Errorf("delete spent refresh tokens: %w", err)
		}
		affected := result.RowsAffected()
		deleted += affected
		if affected < refreshTokenDeleteBatch {
			break
		}
	}
	return deleted, nil
}
