package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type RefreshSessionRecord struct {
	ID         string
	UserID     string
	SecretHash string
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	CreatedAt  time.Time
	// ReplacedBy is the id of the token that superseded this one, or nil when
	// this token has never been rotated.
	ReplacedBy *string
	// ReplacedAt is when this token was first rotated, or nil when it never was.
	ReplacedAt *time.Time
}

// Replaced reports whether this token was rotated but left usable, so it can
// still recover a session whose replacement never reached the client.
func (r RefreshSessionRecord) Replaced() bool {
	return r.ReplacedBy != nil && *r.ReplacedBy != ""
}

const refreshSessionColumns = `id, user_id, token_hash, expires_at, revoked_at, created_at, replaced_by, replaced_at`

func scanRefreshSession(row pgx.Row) (RefreshSessionRecord, error) {
	var session RefreshSessionRecord
	err := row.Scan(&session.ID, &session.UserID, &session.SecretHash, &session.ExpiresAt,
		&session.RevokedAt, &session.CreatedAt, &session.ReplacedBy, &session.ReplacedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return RefreshSessionRecord{}, ErrNotFound
	}
	if err != nil {
		return RefreshSessionRecord{}, fmt.Errorf("get refresh session: %w", err)
	}
	return session, nil
}

func (r *Repository) CreateRefreshSession(ctx context.Context, id, userID, secretHash string, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4)`, id, userID, secretHash, expiresAt)
	if err != nil {
		return fmt.Errorf("create refresh session: %w", err)
	}
	return nil
}

func (r *Repository) GetRefreshSession(ctx context.Context, secretHash string) (RefreshSessionRecord, error) {
	return scanRefreshSession(r.db.QueryRow(ctx,
		`SELECT `+refreshSessionColumns+` FROM refresh_tokens WHERE token_hash = $1`, secretHash))
}

// GetRefreshSessionByID returns a session by its id.
func (r *Repository) GetRefreshSessionByID(ctx context.Context, sessionID string) (RefreshSessionRecord, error) {
	return scanRefreshSession(r.db.QueryRow(ctx,
		`SELECT `+refreshSessionColumns+` FROM refresh_tokens WHERE id = $1`, sessionID))
}

func (r *Repository) RevokeRefreshSession(ctx context.Context, sessionID string) error {
	_, err := r.db.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, sessionID)
	if err != nil {
		return fmt.Errorf("revoke refresh session: %w", err)
	}
	return nil
}

// RevokeAllRefreshSessionsForUser revokes every active refresh token of the
// user and returns how many were revoked.
func (r *Repository) RevokeAllRefreshSessionsForUser(ctx context.Context, userID string) (int64, error) {
	result, err := r.db.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, userID)
	if err != nil {
		return 0, fmt.Errorf("revoke all refresh sessions: %w", err)
	}
	return result.RowsAffected(), nil
}

// RotateRefreshSession replaces oldSessionID with a new token. The old row is
// marked replaced rather than revoked, so a client that never received this
// response can still rotate from the token it holds (see
// RotateReplacedRefreshSession). It stops working as soon as the new token is
// used. Returns ErrNotFound when the old session is gone, revoked or already
// replaced, so a concurrent rotation cannot fork the chain.
func (r *Repository) RotateRefreshSession(ctx context.Context, oldSessionID, newSessionID, userID, newSecretHash string, expiresAt time.Time) error {
	return r.rotateRefreshSession(ctx, oldSessionID, newSessionID, userID, newSecretHash, expiresAt, nil)
}

// RotateReplacedRefreshSession rotates a token that was already replaced, for
// the client that never received the replacement. The unused replacement is
// revoked and a new token takes its place; replaced_at keeps pointing at the
// first rotation, so the window below cannot be extended by using it.
//
// Returns ErrNotFound when the token was not replaced, when it was replaced
// before graceCutoff, or when its replacement has already been used or
// revoked — in the last case the client did receive it, so this is a replay and
// must stay rejected.
func (r *Repository) RotateReplacedRefreshSession(ctx context.Context, oldSessionID, newSessionID, userID, newSecretHash string, expiresAt, graceCutoff time.Time) error {
	return r.rotateRefreshSession(ctx, oldSessionID, newSessionID, userID, newSecretHash, expiresAt, &graceCutoff)
}

// rotateRefreshSession rotates oldSessionID. graceCutoff is nil for a first
// rotation and set for the recovery path, where it is the earliest replacement
// time still allowed.
func (r *Repository) rotateRefreshSession(ctx context.Context, oldSessionID, newSessionID, userID, newSecretHash string, expiresAt time.Time, graceCutoff *time.Time) error {
	fromReplaced := graceCutoff != nil
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin refresh rotation: %w", err)
	}
	defer tx.Rollback(ctx)

	// Lock the old row first so two rotations of the same token serialize.
	var replacedBy *string
	var replacedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT replaced_by, replaced_at FROM refresh_tokens
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
		FOR UPDATE`, oldSessionID, userID).Scan(&replacedBy, &replacedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock refresh session for rotation: %w", err)
	}
	alreadyReplaced := replacedBy != nil && *replacedBy != ""
	if alreadyReplaced != fromReplaced {
		// A first rotation of an already-replaced token, or a recovery rotation
		// of one that was never replaced: either way the caller's view is stale.
		return ErrNotFound
	}
	if fromReplaced && (replacedAt == nil || replacedAt.Before(*graceCutoff)) {
		// Replaced too long ago to be a client still retrying a lost response.
		return ErrNotFound
	}

	if fromReplaced {
		// The replacement the client never saw must be unused: revoking it only
		// now (rather than when it was issued) is what makes a replay of a token
		// the client *did* receive distinguishable from this recovery.
		result, revokeErr := tx.Exec(ctx, `
			UPDATE refresh_tokens
			SET revoked_at = now()
			WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL AND replaced_by IS NULL`, *replacedBy, userID)
		if revokeErr != nil {
			return fmt.Errorf("revoke unused replacement: %w", revokeErr)
		}
		if result.RowsAffected() == 0 {
			return ErrNotFound
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4)`, newSessionID, userID, newSecretHash, expiresAt); err != nil {
		return fmt.Errorf("create rotated refresh session: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE refresh_tokens
		SET replaced_by = $2, replaced_at = COALESCE(replaced_at, now())
		WHERE id = $1`, oldSessionID, newSessionID); err != nil {
		return fmt.Errorf("mark refresh session replaced: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit refresh rotation: %w", err)
	}
	return nil
}
