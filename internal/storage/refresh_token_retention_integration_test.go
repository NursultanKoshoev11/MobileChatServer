package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

// These tests need a migrated database: TEST_DATABASE_URL=postgres://...

func insertRefreshToken(t *testing.T, ctx context.Context, repo *Repository, userID string, expiresAt time.Time) string {
	t.Helper()
	id := "RT-RET-" + integrationID(t)
	if err := repo.CreateRefreshSession(ctx, id, userID, "hash-"+integrationID(t), expiresAt); err != nil {
		t.Fatalf("create refresh session: %v", err)
	}
	return id
}

func refreshTokenExists(t *testing.T, ctx context.Context, repo *Repository, id string) bool {
	t.Helper()
	_, err := repo.GetRefreshSessionByID(ctx, id)
	if err == nil {
		return true
	}
	if errors.Is(err, ErrNotFound) {
		return false
	}
	t.Fatalf("look up refresh token: %v", err)
	return false
}

// Nothing deleted refresh tokens before: every refresh wrote a row and the app
// refreshes every four minutes, so the table only grew. Rows that can still be
// used must survive the purge.
func TestDeleteSpentRefreshTokensKeepsUsableRows(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	user := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))
	cutoff := time.Now().UTC().Add(-24 * time.Hour)

	live := insertRefreshToken(t, ctx, repo, user.ID, time.Now().UTC().Add(time.Hour))

	expired := insertRefreshToken(t, ctx, repo, user.ID, time.Now().UTC().Add(-48*time.Hour))

	revoked := insertRefreshToken(t, ctx, repo, user.ID, time.Now().UTC().Add(time.Hour))
	if _, err := pool.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() - interval '48 hours' WHERE id = $1`, revoked); err != nil {
		t.Fatalf("age the revoked token: %v", err)
	}

	rotated := insertRefreshToken(t, ctx, repo, user.ID, time.Now().UTC().Add(time.Hour))
	if _, err := pool.Exec(ctx, `UPDATE refresh_tokens SET replaced_by = 'RT-GONE', replaced_at = now() - interval '48 hours' WHERE id = $1`, rotated); err != nil {
		t.Fatalf("age the rotated token: %v", err)
	}

	// Rotated moments ago: still the token a client retrying a lost response
	// holds, so the purge must leave it alone.
	recentlyRotated := insertRefreshToken(t, ctx, repo, user.ID, time.Now().UTC().Add(time.Hour))
	if _, err := pool.Exec(ctx, `UPDATE refresh_tokens SET replaced_by = 'RT-RECENT', replaced_at = now() WHERE id = $1`, recentlyRotated); err != nil {
		t.Fatalf("mark the recently rotated token: %v", err)
	}

	deleted, err := repo.DeleteSpentRefreshTokensBefore(ctx, cutoff, 10)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if deleted < 3 {
		t.Fatalf("expected at least the three spent rows to go, deleted %d", deleted)
	}

	for name, id := range map[string]string{"live": live, "recently rotated": recentlyRotated} {
		if !refreshTokenExists(t, ctx, repo, id) {
			t.Fatalf("%s token should have survived the purge", name)
		}
	}
	for name, id := range map[string]string{"expired": expired, "revoked": revoked, "rotated": rotated} {
		if refreshTokenExists(t, ctx, repo, id) {
			t.Fatalf("%s token should have been purged", name)
		}
	}
}

// The purge works in batches so it never holds a long lock; several batches in
// one run must clear everything that qualifies.
func TestDeleteSpentRefreshTokensWorksInBatches(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	user := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))

	const rows = 12
	for i := 0; i < rows; i++ {
		insertRefreshToken(t, ctx, repo, user.ID, time.Now().UTC().Add(-48*time.Hour))
	}
	var before int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM refresh_tokens WHERE user_id = $1`, user.ID).Scan(&before); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if before < rows {
		t.Fatalf("expected at least %d rows, got %d", rows, before)
	}

	if _, err := repo.DeleteSpentRefreshTokensBefore(ctx, time.Now().UTC().Add(-24*time.Hour), 10); err != nil {
		t.Fatalf("purge: %v", err)
	}
	var after int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM refresh_tokens WHERE user_id = $1`, user.ID).Scan(&after); err != nil {
		t.Fatalf("count rows after: %v", err)
	}
	if after != 0 {
		t.Fatalf("expected every expired row to go, %d left", after)
	}
}
