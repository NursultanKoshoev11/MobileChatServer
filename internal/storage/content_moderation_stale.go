package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/domain"
)

// ListStalePendingContentModerationItems returns held content created before
// cutoff that nobody has reviewed, oldest first.
//
// Nothing used to ask this question, and nothing acted on the answer: three
// items sat pending in production for 69 and 144 days, their content never
// published and their authors never told.
func (r *Repository) ListStalePendingContentModerationItems(ctx context.Context, cutoff time.Time, limit int) ([]domain.ContentModerationItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	query := `
		SELECT c.id, c.group_id, c.content_type, c.author_id, COALESCE(u.display_name, ''),
		       COALESCE(c.target_id, ''), COALESCE(c.title, ''), c.body,
		       COALESCE(c.request_type, ''), COALESCE(c.interaction_mode, ''), c.status,
		       c.decision, c.reasons, c.provider, COALESCE(c.provider_model, ''),
		       COALESCE(c.provider_response_id, ''), c.provider_scores::text,
		       COALESCE(c.published_resource_id, ''), c.created_at, c.reviewed_at,
		       COALESCE(c.reviewed_by, '')
		FROM content_moderation_items c
		LEFT JOIN users u ON u.id = c.author_id
		WHERE c.status = 'pending' AND c.created_at < $1
		ORDER BY c.created_at
		LIMIT $2`
	rows, err := r.db.Query(ctx, query, cutoff, limit)
	if err != nil {
		return nil, fmt.Errorf("list stale pending content moderation items: %w", err)
	}
	defer rows.Close()
	items := make([]domain.ContentModerationItem, 0)
	for rows.Next() {
		item, err := scanContentModerationItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
