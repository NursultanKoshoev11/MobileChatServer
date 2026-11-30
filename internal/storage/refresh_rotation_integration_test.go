package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

// These tests need a migrated database: TEST_DATABASE_URL=postgres://...

func seedRefreshSession(t *testing.T, ctx context.Context, repo *Repository, userID string) (sessionID, hash string) {
	t.Helper()
	sessionID = "RT-IT-" + integrationID(t)
	hash = "hash-" + integrationID(t)
	if err := repo.CreateRefreshSession(ctx, sessionID, userID, hash, time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("create refresh session: %v", err)
	}
	return sessionID, hash
}

// The bug this covers: rotation revoked the old token at once, so a client
// whose response was lost had nothing left to retry with and was signed out,
// needing a fresh SMS code. The token it still holds must buy one more
// rotation while the replacement it never saw is unused.
func TestRotateReplacedRefreshSessionRecoversALostResponse(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	user := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))

	first, firstHash := seedRefreshSession(t, ctx, repo, user.ID)
	second := "RT-IT-" + integrationID(t)
	if err := repo.RotateRefreshSession(ctx, first, second, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("first rotation: %v", err)
	}

	// The client never received `second`, so the token it holds still resolves
	// and still reports itself rotatable.
	record, err := repo.GetRefreshSession(ctx, firstHash)
	if err != nil {
		t.Fatalf("the token the client still holds should resolve: %v", err)
	}
	if record.RevokedAt != nil {
		t.Fatal("rotation must not revoke the old token outright; that is what signed users out")
	}
	if !record.Replaced() {
		t.Fatal("the old token should report itself replaced")
	}

	third := "RT-IT-" + integrationID(t)
	if err := repo.RotateReplacedRefreshSession(ctx, first, third, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour), withinWindow()); err != nil {
		t.Fatalf("recovery rotation: %v", err)
	}

	// The replacement nobody used is revoked, and the old token now points at
	// the token the client just received.
	unused, err := repo.GetRefreshSessionByID(ctx, second)
	if err != nil {
		t.Fatalf("load the unused replacement: %v", err)
	}
	if unused.RevokedAt == nil {
		t.Fatal("the replacement the client never saw should be revoked")
	}
	again, err := repo.GetRefreshSessionByID(ctx, first)
	if err != nil {
		t.Fatalf("reload the old token: %v", err)
	}
	if again.ReplacedBy == nil || *again.ReplacedBy != third {
		t.Fatalf("old token should point at the new replacement, got %v", again.ReplacedBy)
	}
	if again.ReplacedAt == nil {
		t.Fatal("replaced_at should survive the recovery rotation as the first rotation time")
	}
}

// Once the client has used its new token, the old one is spent: presenting it
// again is a replay and must be refused, however it is routed.
func TestRotateRefreshSessionRefusesAReplayOnceTheReplacementWasUsed(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	user := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))

	first, _ := seedRefreshSession(t, ctx, repo, user.ID)
	second := "RT-IT-" + integrationID(t)
	secondHash := "hash-" + integrationID(t)
	if err := repo.RotateRefreshSession(ctx, first, second, user.ID, secondHash, time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("first rotation: %v", err)
	}
	// The client received and used `second`.
	third := "RT-IT-" + integrationID(t)
	if err := repo.RotateRefreshSession(ctx, second, third, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("second rotation: %v", err)
	}

	replay := "RT-IT-" + integrationID(t)
	err := repo.RotateReplacedRefreshSession(ctx, first, replay, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour), withinWindow())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("replay of a spent token should be refused, got %v", err)
	}
	if err := repo.RotateRefreshSession(ctx, first, replay, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a replaced token must not take the first-rotation path, got %v", err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM refresh_tokens WHERE id = $1)`, replay).Scan(&exists); err != nil {
		t.Fatalf("check refused rotation: %v", err)
	}
	if exists {
		t.Fatal("a refused rotation must not leave a usable token behind")
	}
}

// Logging out revokes the token, and a revoked token is not recoverable.
func TestRotateReplacedRefreshSessionRefusesARevokedToken(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	user := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))

	first, firstHash := seedRefreshSession(t, ctx, repo, user.ID)
	second := "RT-IT-" + integrationID(t)
	if err := repo.RotateRefreshSession(ctx, first, second, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("first rotation: %v", err)
	}
	if _, err := repo.RevokeAllRefreshSessionsForUser(ctx, user.ID); err != nil {
		t.Fatalf("revoke all sessions: %v", err)
	}

	record, err := repo.GetRefreshSession(ctx, firstHash)
	if err != nil {
		t.Fatalf("load revoked token: %v", err)
	}
	if refreshSessionRotatableForTest(record) {
		t.Fatal("a revoked token must not be rotatable")
	}
	next := "RT-IT-" + integrationID(t)
	if err := repo.RotateReplacedRefreshSession(ctx, first, next, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour), withinWindow()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recovery of a revoked token should be refused, got %v", err)
	}
}

// Two rotations racing on the same token must produce one new token, not two
// live chains.
func TestRotateRefreshSessionIsSerializedPerToken(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	user := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))

	first, _ := seedRefreshSession(t, ctx, repo, user.ID)
	// Build the ids on the test goroutine: integrationID reports failures
	// through t, which may not be used from another goroutine.
	type attempt struct{ id, hash string }
	attempts := []attempt{
		{"RT-IT-" + integrationID(t), "hash-" + integrationID(t)},
		{"RT-IT-" + integrationID(t), "hash-" + integrationID(t)},
	}
	expiresAt := time.Now().UTC().Add(time.Hour)
	results := make(chan error, len(attempts))
	for _, next := range attempts {
		go func(next attempt) {
			results <- repo.RotateRefreshSession(ctx, first, next.id, user.ID, next.hash, expiresAt)
		}(next)
	}
	var succeeded, refused int
	for range attempts {
		switch err := <-results; {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrNotFound):
			refused++
		default:
			t.Fatalf("unexpected rotation error: %v", err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("expected exactly one rotation to win, got %d succeeded and %d refused", succeeded, refused)
	}
}

// A replaced token stops recovering once the window has passed, even though
// its replacement was never used. That is what keeps a token which leaks later
// — into a log, a crash dump, an old device backup — as dead as before.
func TestRotateReplacedRefreshSessionRefusesAnOldReplacement(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	user := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))

	first, _ := seedRefreshSession(t, ctx, repo, user.ID)
	second := "RT-IT-" + integrationID(t)
	if err := repo.RotateRefreshSession(ctx, first, second, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("first rotation: %v", err)
	}

	// Within the window the replaced token still recovers.
	third := "RT-IT-" + integrationID(t)
	if err := repo.RotateReplacedRefreshSession(ctx, first, third, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour), withinWindow()); err != nil {
		t.Fatalf("recovery inside the window: %v", err)
	}

	// Past it, it does not. A cutoff in the future stands in for a rotation
	// that happened longer ago than the grace allows.
	fourth := "RT-IT-" + integrationID(t)
	err := repo.RotateReplacedRefreshSession(ctx, first, fourth, user.ID, "hash-"+integrationID(t), time.Now().UTC().Add(time.Hour), time.Now().UTC().Add(time.Minute))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("recovery past the window should be refused, got %v", err)
	}

	// Recovering did not move the window: replaced_at still marks the first
	// rotation, so repeated recoveries cannot extend it indefinitely.
	record, err := repo.GetRefreshSessionByID(ctx, first)
	if err != nil {
		t.Fatalf("reload the old token: %v", err)
	}
	if record.ReplacedAt == nil {
		t.Fatal("replaced_at should be set")
	}
	if time.Since(*record.ReplacedAt) > time.Minute {
		t.Fatalf("replaced_at looks wrong: %s", record.ReplacedAt)
	}
}

// withinWindow is a grace cutoff that any just-made rotation satisfies.
func withinWindow() time.Time { return time.Now().UTC().Add(-time.Hour) }

func refreshSessionRotatableForTest(record RefreshSessionRecord) bool {
	return record.RevokedAt == nil && !time.Now().UTC().After(record.ExpiresAt)
}
