package service

import (
	"context"
	"errors"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/storage"
)

// Refresh-token rotation is shared by the phone sessions and the older
// email/password sessions, and both must treat a replaced token the same way,
// so the rules live here rather than in each Refresh.
//
// Rotation marks the old token replaced instead of revoking it outright, so a
// client whose response never arrived can rotate once more from the token it
// still holds. Without that, one dropped response signed the user out and cost
// a new SMS code.
//
// This deliberately narrows an earlier rule that rejected every rotated-out
// token (internal/e2e/hardening_test.go). Two conditions keep the opening as
// small as the fix allows:
//
//  1. the replacement must never have been used — once it has, the client did
//     receive it, so presenting the old token is a replay;
//  2. the rotation must have happened within refreshRotationGrace.
//
// Condition 2 is what keeps an old token that leaked later — into a log, a
// crash dump, a device backup — as dead as it was before: it is inert within
// minutes of its rotation, whether or not its replacement was ever used.

// refreshRotationGrace is how long after a rotation the replaced token can
// still recover the session. It covers the client's whole retry ladder for a
// lost response (15s, then 30s, then 60s) with room for a short trip through
// the background, and little more.
const refreshRotationGrace = 5 * time.Minute

// refreshSessionRotatable reports whether record may still be rotated: not
// revoked (logged out) and not past its own expiry.
func refreshSessionRotatable(record storage.RefreshSessionRecord, now time.Time) bool {
	return record.RevokedAt == nil && !now.After(record.ExpiresAt)
}

// rotateRefreshSession rotates record into a new token, taking the recovery
// path when record was already replaced. It returns ErrUnauthorized when the
// server will not rotate it: a replay of a token whose replacement was used, a
// replaced token past the grace window, or a concurrent rotation that got there
// first.
func rotateRefreshSession(ctx context.Context, repo *storage.Repository, record storage.RefreshSessionRecord, newSessionID, newSecretHash string, expiresAt time.Time, now time.Time) error {
	var err error
	if record.Replaced() {
		err = repo.RotateReplacedRefreshSession(ctx, record.ID, newSessionID, record.UserID, newSecretHash, expiresAt, now.Add(-refreshRotationGrace))
	} else {
		err = repo.RotateRefreshSession(ctx, record.ID, newSessionID, record.UserID, newSecretHash, expiresAt)
	}
	if errors.Is(err, storage.ErrNotFound) {
		return ErrUnauthorized
	}
	return err
}
