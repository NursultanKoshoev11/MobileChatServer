package storage

import (
	"context"
	"testing"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
)

// These tests need a migrated database: TEST_DATABASE_URL=postgres://...

func createUploadTestGroup(t *testing.T, ctx context.Context, repo *Repository, pool *pgxpool.Pool, owner domain.User) domain.Group {
	t.Helper()
	group, err := repo.CreateGroup(ctx, domain.Group{
		ID:         "G-IT-" + integrationID(t),
		OwnerID:    owner.ID,
		Title:      "Upload retention group",
		Visibility: domain.VisibilityPrivate,
	})
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM groups WHERE id = $1`, group.ID) })
	return group
}

func insertUpload(t *testing.T, ctx context.Context, repo *Repository, groupID, uploaderID string, age time.Duration) string {
	t.Helper()
	id := "PF-" + integrationID(t)
	if _, err := repo.ReserveUpload(ctx, UploadedFile{
		ID:          id,
		GroupID:     groupID,
		UploaderID:  uploaderID,
		SizeBytes:   1024,
		ContentType: "image/png",
		StoragePath: groupID + "/" + id + ".png",
	}, 0, time.Now().UTC().Add(-time.Hour)); err != nil {
		t.Fatalf("reserve upload: %v", err)
	}
	// ReserveUpload also clears referenced_at via the column default, so age
	// the row to stand in for an upload made earlier.
	if age > 0 {
		if _, err := repo.db.Exec(ctx, `UPDATE uploaded_files SET created_at = now() - $2::interval WHERE id = $1`, id, age.String()); err != nil {
			t.Fatalf("age upload: %v", err)
		}
	}
	return id
}

// An upload no post was built from is reclaimed once it is old enough; one a
// post claimed is kept, and so is a recent one that may still be in use.
func TestUnreferencedUploadsAreReclaimedAndClaimedOnesKept(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	owner := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))
	group := createUploadTestGroup(t, ctx, repo, pool, owner)

	abandoned := insertUpload(t, ctx, repo, group.ID, owner.ID, 48*time.Hour)
	claimed := insertUpload(t, ctx, repo, group.ID, owner.ID, 48*time.Hour)
	recent := insertUpload(t, ctx, repo, group.ID, owner.ID, 0)

	if err := repo.MarkUploadsReferenced(ctx, group.ID, []string{claimed}); err != nil {
		t.Fatalf("mark referenced: %v", err)
	}

	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	listed, err := repo.ListUnreferencedUploadsBefore(ctx, cutoff, 100)
	if err != nil {
		t.Fatalf("list unreferenced: %v", err)
	}
	found := map[string]bool{}
	for _, file := range listed {
		found[file.ID] = true
	}
	if !found[abandoned] {
		t.Fatal("the abandoned upload should be listed for reclaiming")
	}
	if found[claimed] {
		t.Fatal("an upload a post claimed must never be listed")
	}
	if found[recent] {
		t.Fatal("a recent upload must not be listed; it may still be in use")
	}

	deleted, err := repo.DeleteUnreferencedUploads(ctx, []string{abandoned, claimed})
	if err != nil {
		t.Fatalf("delete unreferenced: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("expected only the abandoned row to go, deleted %d", deleted)
	}
	var claimedStillThere bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM uploaded_files WHERE id = $1)`, claimed).Scan(&claimedStillThere); err != nil {
		t.Fatalf("check claimed upload: %v", err)
	}
	if !claimedStillThere {
		t.Fatal("the claimed upload's record was deleted; its post would lose its media")
	}
}

// Marking is scoped to the group that owns the file, so a body cannot claim
// another group's upload even if it names the id.
func TestMarkUploadsReferencedIsScopedToTheGroup(t *testing.T) {
	repo, pool, ctx := openIntegrationRepo(t)
	owner := createIntegrationUser(t, ctx, repo, pool, randomTestPhone(t))
	group := createUploadTestGroup(t, ctx, repo, pool, owner)
	other := createUploadTestGroup(t, ctx, repo, pool, owner)

	upload := insertUpload(t, ctx, repo, group.ID, owner.ID, 48*time.Hour)

	if err := repo.MarkUploadsReferenced(ctx, other.ID, []string{upload}); err != nil {
		t.Fatalf("mark referenced in the wrong group: %v", err)
	}

	listed, err := repo.ListUnreferencedUploadsBefore(ctx, time.Now().UTC().Add(-24*time.Hour), 100)
	if err != nil {
		t.Fatalf("list unreferenced: %v", err)
	}
	for _, file := range listed {
		if file.ID == upload {
			return
		}
	}
	t.Fatal("claiming from another group marked the file referenced")
}
