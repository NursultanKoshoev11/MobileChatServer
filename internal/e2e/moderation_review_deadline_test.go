package e2e_test

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// Held content used to wait for a moderator indefinitely. In production three
// items waited 69 and 144 days: never published, their authors never told.
// After the deadline it publishes itself.

func backdateModerationItem(t *testing.T, itemID string, age time.Duration) {
	t.Helper()
	_, err := requireEnv(t).db.Pool.Exec(context.Background(),
		`UPDATE content_moderation_items SET created_at = now() - $2::interval WHERE id = $1`,
		itemID, age.String())
	if err != nil {
		t.Fatalf("backdate moderation item: %v", err)
	}
}

func pendingItemID(t *testing.T, groupID string) string {
	t.Helper()
	var id string
	err := requireEnv(t).db.Pool.QueryRow(context.Background(),
		`SELECT id FROM content_moderation_items WHERE group_id = $1 AND status = 'pending' ORDER BY created_at DESC LIMIT 1`,
		groupID).Scan(&id)
	if err != nil {
		t.Fatalf("find pending moderation item: %v", err)
	}
	return id
}

func moderationItemStatus(t *testing.T, itemID string) string {
	t.Helper()
	var status string
	if err := requireEnv(t).db.Pool.QueryRow(context.Background(),
		`SELECT status FROM content_moderation_items WHERE id = $1`, itemID).Scan(&status); err != nil {
		t.Fatalf("read moderation item status: %v", err)
	}
	return status
}

func TestE2EHeldContentPublishesItselfAfterTheReviewDeadline(t *testing.T) {
	a := newAPI(t)
	admin := a.platformAdmin()
	owner := a.newUser("Deadline Owner")
	group := createOwnedGroup(t, owner, admin, "Review deadline group "+uniqueSuffix())

	// The fake moderator holds anything carrying heldMarker.
	res := owner.do(http.MethodPost, "/api/groups/"+group.ID+"/requests", map[string]string{
		"request_type":     "complaint",
		"interaction_mode": "discussion",
		"title":            "Held request " + uniqueSuffix(),
		"body":             "Water has been off for three days " + heldMarker,
	})
	if res.Status != http.StatusAccepted {
		t.Fatalf("expected the request to be held for review (202), got %d %s", res.Status, res.str())
	}

	// Nothing is published while it waits.
	var listed []map[string]any
	owner.mustDo(http.StatusOK, http.MethodGet, "/api/groups/"+group.ID+"/requests", nil).json(t, &listed)
	if len(listed) != 0 {
		t.Fatalf("held content must not be visible before review, got %d requests", len(listed))
	}

	itemID := pendingItemID(t, group.ID)

	// Not yet overdue: the deadline must leave it alone. Assertions are about
	// this item, never about a global count — the suite shares one database and
	// other tests hold content of their own.
	if _, err := requireEnv(t).svc.AutoApproveStaleModerationItems(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("deadline pass: %v", err)
	}
	if got := moderationItemStatus(t, itemID); got != "pending" {
		t.Fatalf("a fresh item must not be published, status = %q", got)
	}

	backdateModerationItem(t, itemID, 8*24*time.Hour)

	if _, err := requireEnv(t).svc.AutoApproveStaleModerationItems(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("deadline pass after backdating: %v", err)
	}
	if got := moderationItemStatus(t, itemID); got != "approved" {
		t.Fatalf("an overdue item should have been published, status = %q", got)
	}

	// The content is live now, and the author can see it.
	owner.mustDo(http.StatusOK, http.MethodGet, "/api/groups/"+group.ID+"/requests", nil).json(t, &listed)
	if len(listed) != 1 {
		t.Fatalf("expected the held request to be published, got %d requests", len(listed))
	}

	// The item records that nobody reviewed it, which is what reviewed_by being
	// nullable is for.
	var status string
	var reviewedBy *string
	var reviewedAt *time.Time
	if err := requireEnv(t).db.Pool.QueryRow(context.Background(),
		`SELECT status, reviewed_by, reviewed_at FROM content_moderation_items WHERE id = $1`, itemID).
		Scan(&status, &reviewedBy, &reviewedAt); err != nil {
		t.Fatalf("reload item: %v", err)
	}
	if status != "approved" {
		t.Fatalf("status = %q, want approved", status)
	}
	if reviewedBy != nil {
		t.Fatalf("reviewed_by = %q, want NULL: no person reviewed this", *reviewedBy)
	}
	if reviewedAt == nil {
		t.Fatal("reviewed_at should be set")
	}

	// And it is recorded as automatic, not as somebody's decision.
	var events int
	if err := requireEnv(t).db.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_events WHERE resource_id = $1 AND event_type = 'content_moderation_auto_approved' AND actor_user_id IS NULL`,
		itemID).Scan(&events); err != nil {
		t.Fatalf("count audit events: %v", err)
	}
	if events != 1 {
		t.Fatalf("expected one actorless auto-approval audit event, got %d", events)
	}

	// A second pass must not publish it twice.
	if _, err := requireEnv(t).svc.AutoApproveStaleModerationItems(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	owner.mustDo(http.StatusOK, http.MethodGet, "/api/groups/"+group.ID+"/requests", nil).json(t, &listed)
	if len(listed) != 1 {
		t.Fatalf("a second pass republished the content: %d requests", len(listed))
	}
}

// A moderator's own approval still works and still attributes the decision.
func TestE2EModeratorApprovalStillRecordsWhoDecided(t *testing.T) {
	a := newAPI(t)
	admin := a.platformAdmin()
	owner := a.newUser("Approver Owner")
	group := createOwnedGroup(t, owner, admin, "Manual review group "+uniqueSuffix())

	res := owner.do(http.MethodPost, "/api/groups/"+group.ID+"/requests", map[string]string{
		"request_type":     "complaint",
		"interaction_mode": "discussion",
		"title":            "Held for a person " + uniqueSuffix(),
		"body":             "Street lamp is out " + heldMarker,
	})
	if res.Status != http.StatusAccepted {
		t.Fatalf("expected 202, got %d %s", res.Status, res.str())
	}
	itemID := pendingItemID(t, group.ID)

	owner.mustDo(http.StatusOK, http.MethodPost, "/api/moderation/items/"+itemID+"/approve", nil)

	var reviewedBy *string
	if err := requireEnv(t).db.Pool.QueryRow(context.Background(),
		`SELECT reviewed_by FROM content_moderation_items WHERE id = $1`, itemID).Scan(&reviewedBy); err != nil {
		t.Fatalf("reload item: %v", err)
	}
	if reviewedBy == nil || *reviewedBy != owner.ID {
		t.Fatalf("reviewed_by = %v, want %s", reviewedBy, owner.ID)
	}
}
