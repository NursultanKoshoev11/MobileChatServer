package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/domain"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) CreateContentModerationItem(ctx context.Context, item domain.ContentModerationItem) (domain.ContentModerationItem, error) {
	if item.Status == "" {
		item.Status = domain.ContentModerationStatusPending
	}
	if item.ProviderScoresJSON == "" {
		item.ProviderScoresJSON = "{}"
	}
	reasonsJSON, err := json.Marshal(item.Reasons)
	if err != nil {
		return domain.ContentModerationItem{}, fmt.Errorf("marshal moderation reasons: %w", err)
	}
	query := `
		INSERT INTO content_moderation_items (
			id, group_id, content_type, author_id, target_id, title, body, request_type,
			interaction_mode, status, decision, reasons, provider, provider_model,
			provider_response_id, provider_scores, published_resource_id, created_at
		) VALUES (
			$1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''), $7, NULLIF($8, ''),
			NULLIF($9, ''), $10, $11, $12::jsonb, $13, NULLIF($14, ''),
			NULLIF($15, ''), $16::jsonb, NULLIF($17, ''), now()
		)
		RETURNING created_at`
	if err := r.db.QueryRow(ctx, query,
		item.ID,
		item.GroupID,
		item.ContentType,
		item.AuthorID,
		item.TargetID,
		item.Title,
		item.Body,
		item.RequestType,
		item.InteractionMode,
		item.Status,
		item.Decision,
		string(reasonsJSON),
		item.Provider,
		item.ProviderModel,
		item.ProviderResponseID,
		item.ProviderScoresJSON,
		item.PublishedResourceID,
	).Scan(&item.CreatedAt); err != nil {
		return domain.ContentModerationItem{}, fmt.Errorf("create content moderation item: %w", err)
	}
	user, err := r.GetUserByID(ctx, item.AuthorID)
	if err == nil {
		item.AuthorName = user.DisplayName
	}
	return item, nil
}

func (r *Repository) ListContentModerationItems(ctx context.Context, groupID string, status domain.ContentModerationStatus, limit int) ([]domain.ContentModerationItem, error) {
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
		WHERE c.group_id = $1 AND ($2::text = '' OR c.status = $2)
		ORDER BY c.created_at DESC
		LIMIT $3`
	rows, err := r.db.Query(ctx, query, groupID, string(status), limit)
	if err != nil {
		return nil, fmt.Errorf("list content moderation items: %w", err)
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

func (r *Repository) CountContentModerationItems(ctx context.Context, groupID string, status domain.ContentModerationStatus) (int, error) {
	var count int
	if err := r.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM content_moderation_items
		WHERE group_id = $1 AND ($2::text = '' OR status = $2)`, groupID, string(status)).Scan(&count); err != nil {
		return 0, fmt.Errorf("count content moderation items: %w", err)
	}
	return count, nil
}

func (r *Repository) CountRecentRejectedContentModerationItems(ctx context.Context, groupID, authorID string, since time.Time) (int, error) {
	var count int
	if err := r.db.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM content_moderation_items
		WHERE group_id = $1
		  AND author_id = $2
		  AND status = 'rejected'
		  AND COALESCE(reviewed_at, created_at) >= $3`, groupID, authorID, since).Scan(&count); err != nil {
		return 0, fmt.Errorf("count recent rejected moderation items: %w", err)
	}
	return count, nil
}

func (r *Repository) ListContentModerationAdminUserIDs(ctx context.Context, groupID string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT user_id
		FROM group_members
		WHERE group_id = $1 AND role IN ('owner', 'admin')
		UNION
		SELECT id
		FROM users
		WHERE role IN ('platform_admin', 'super_admin')`, groupID)
	if err != nil {
		return nil, fmt.Errorf("list content moderation admins: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *Repository) GetContentModerationItem(ctx context.Context, itemID string) (domain.ContentModerationItem, error) {
	return r.getContentModerationItem(ctx, itemID, false)
}

// LockContentModerationItem serializes moderation decisions for one queue row.
func (r *Repository) LockContentModerationItem(ctx context.Context, itemID string) (domain.ContentModerationItem, error) {
	return r.getContentModerationItem(ctx, itemID, true)
}

func (r *Repository) getContentModerationItem(ctx context.Context, itemID string, lock bool) (domain.ContentModerationItem, error) {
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
		WHERE c.id = $1`
	if lock {
		query += ` FOR UPDATE OF c`
	}
	row := r.db.QueryRow(ctx, query, itemID)
	item, err := scanContentModerationItem(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ContentModerationItem{}, ErrNotFound
	}
	if err != nil {
		return domain.ContentModerationItem{}, err
	}
	return item, nil
}

// LockGroupModerator checks group-scoped moderation permission and locks the
// matching role row until the surrounding transaction finishes. The project
// super admin retains their platform-wide moderation capability.
func (r *Repository) LockGroupModerator(ctx context.Context, userID, groupID string) error {
	var role domain.GroupRole
	memberErr := r.db.QueryRow(ctx, `
		SELECT role FROM group_members WHERE group_id=$1 AND user_id=$2 FOR SHARE`, groupID, userID).Scan(&role)
	if memberErr != nil && !errors.Is(memberErr, pgx.ErrNoRows) {
		return fmt.Errorf("lock group moderator role: %w", memberErr)
	}
	if memberErr == nil && (role == domain.RoleOwner || role == domain.RoleAdmin) {
		return nil
	}

	var userRole domain.UserRole
	userErr := r.db.QueryRow(ctx, `SELECT role FROM users WHERE id=$1 FOR SHARE`, userID).Scan(&userRole)
	if userErr != nil {
		if errors.Is(userErr, pgx.ErrNoRows) {
			return ErrForbidden
		}
		return fmt.Errorf("lock platform moderator role: %w", userErr)
	}
	if userRole.CanModerateAnyGroup() {
		return nil
	}
	return ErrForbidden
}

func (r *Repository) ensureGroupModerator(ctx context.Context, userID, groupID string) error {
	role, memberErr := r.GetMemberRole(ctx, groupID, userID)
	if memberErr == nil && (role == domain.RoleOwner || role == domain.RoleAdmin) {
		return nil
	}
	if memberErr != nil && !errors.Is(memberErr, ErrForbidden) {
		return memberErr
	}
	user, userErr := r.GetUserByID(ctx, userID)
	if userErr == nil && user.Role.CanModerateAnyGroup() {
		return nil
	}
	if userErr != nil && !errors.Is(userErr, ErrNotFound) {
		return userErr
	}
	return ErrForbidden
}

func (r *Repository) ReviewContentModerationItem(ctx context.Context, itemID string, status domain.ContentModerationStatus, reviewerID string, publishedResourceID string) (domain.ContentModerationItem, error) {
	query := `
		UPDATE content_moderation_items
		SET status = $1,
		    reviewed_by = NULLIF($2, ''),
		    reviewed_at = now(),
		    published_resource_id = NULLIF($3, '')
		WHERE id = $4 AND status = 'pending'
		RETURNING id, group_id, content_type, author_id, COALESCE(target_id, ''),
		          COALESCE(title, ''), body, COALESCE(request_type, ''), COALESCE(interaction_mode, ''),
		          status, decision, reasons, provider, COALESCE(provider_model, ''),
		          COALESCE(provider_response_id, ''), provider_scores::text,
		          COALESCE(published_resource_id, ''), created_at, reviewed_at, COALESCE(reviewed_by, '')`
	var item domain.ContentModerationItem
	var reasonsRaw []byte
	if err := r.db.QueryRow(ctx, query, status, reviewerID, publishedResourceID, itemID).Scan(
		&item.ID,
		&item.GroupID,
		&item.ContentType,
		&item.AuthorID,
		&item.TargetID,
		&item.Title,
		&item.Body,
		&item.RequestType,
		&item.InteractionMode,
		&item.Status,
		&item.Decision,
		&reasonsRaw,
		&item.Provider,
		&item.ProviderModel,
		&item.ProviderResponseID,
		&item.ProviderScoresJSON,
		&item.PublishedResourceID,
		&item.CreatedAt,
		&item.ReviewedAt,
		&item.ReviewedBy,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ContentModerationItem{}, ErrNotFound
		}
		return domain.ContentModerationItem{}, fmt.Errorf("review content moderation item: %w", err)
	}
	_ = json.Unmarshal(reasonsRaw, &item.Reasons)
	user, err := r.GetUserByID(ctx, item.AuthorID)
	if err == nil {
		item.AuthorName = user.DisplayName
	}
	return item, nil
}

type contentModerationScanner interface {
	Scan(dest ...any) error
}

func scanContentModerationItem(row contentModerationScanner) (domain.ContentModerationItem, error) {
	var item domain.ContentModerationItem
	var reasonsRaw []byte
	if err := row.Scan(
		&item.ID,
		&item.GroupID,
		&item.ContentType,
		&item.AuthorID,
		&item.AuthorName,
		&item.TargetID,
		&item.Title,
		&item.Body,
		&item.RequestType,
		&item.InteractionMode,
		&item.Status,
		&item.Decision,
		&reasonsRaw,
		&item.Provider,
		&item.ProviderModel,
		&item.ProviderResponseID,
		&item.ProviderScoresJSON,
		&item.PublishedResourceID,
		&item.CreatedAt,
		&item.ReviewedAt,
		&item.ReviewedBy,
	); err != nil {
		return domain.ContentModerationItem{}, err
	}
	_ = json.Unmarshal(reasonsRaw, &item.Reasons)
	return item, nil
}
