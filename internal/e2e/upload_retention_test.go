package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// An upload a post was built from must never be reclaimed — reclaiming it
// would take a photo out of a live post. The marking happens when the post is
// submitted, so this checks it through the real HTTP flow rather than at the
// repository.

type uploadedFilePayload struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

func uploadPhoto(t *testing.T, u *user, groupID string) uploadedFilePayload {
	t.Helper()
	res := uploadFile(u, groupID)
	if res.Status != http.StatusCreated {
		t.Fatalf("upload: %d %s", res.Status, res.str())
	}
	var file uploadedFilePayload
	res.json(t, &file)
	if file.ID == "" || file.URL == "" {
		t.Fatalf("upload returned no file reference: %s", res.str())
	}
	return file
}

func TestE2EUploadUsedByAPostIsNotReclaimable(t *testing.T) {
	a := newAPI(t)
	admin := a.platformAdmin()
	owner := a.newUser("Upload Owner")
	group := createOwnedGroup(t, owner, admin, "Upload retention group "+uniqueSuffix())

	used := uploadPhoto(t, owner, group.ID)
	abandoned := uploadPhoto(t, owner, group.ID)

	body, err := json.Marshal(map[string]any{
		"version": 1,
		"text":    "A post that carries an uploaded photo",
		"photos":  []map[string]string{{"file_id": used.ID, "url": used.URL}},
	})
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}
	owner.mustDo(http.StatusCreated, http.MethodPost, "/api/groups/"+group.ID+"/requests", map[string]string{
		"request_type":     "complaint",
		"interaction_mode": "discussion",
		"title":            "Post with a photo",
		"body":             string(body),
	})

	// Both files are still served; the post's photo must stay that way.
	for name, file := range map[string]uploadedFilePayload{"used": used, "abandoned": abandoned} {
		if res := owner.do(http.MethodGet, fmt.Sprintf("/api/public-files/%s/%s", group.ID, file.ID), nil); res.Status != http.StatusOK {
			t.Fatalf("%s file should still be served: %d", name, res.Status)
		}
	}

	// What the retention job would reclaim right now: nothing, because both
	// uploads are younger than the grace period.
	nothingYet := listReclaimableUploads(t, group.ID)
	if len(nothingYet) != 0 {
		t.Fatalf("no upload is old enough to reclaim yet, got %v", nothingYet)
	}

	// Aged past the grace period, only the abandoned one qualifies.
	ageUploads(t, group.ID)
	reclaimable := listReclaimableUploads(t, group.ID)
	if len(reclaimable) != 1 || reclaimable[0] != abandoned.ID {
		t.Fatalf("expected only the abandoned upload to be reclaimable, got %v", reclaimable)
	}
}

// ageUploads backdates this group's uploads so the retention window has passed.
func ageUploads(t *testing.T, groupID string) {
	t.Helper()
	if _, err := requireEnv(t).db.Pool.Exec(context.Background(), `UPDATE uploaded_files SET created_at = now() - interval '48 hours' WHERE group_id = $1`, groupID); err != nil {
		t.Fatalf("age uploads: %v", err)
	}
}

// listReclaimableUploads returns the ids the retention job would reclaim,
// asking the database the same question the job does.
func listReclaimableUploads(t *testing.T, groupID string) []string {
	t.Helper()
	rows, err := requireEnv(t).db.Pool.Query(context.Background(), `
		SELECT id FROM uploaded_files
		WHERE group_id = $1 AND referenced_at IS NULL AND created_at < now() - interval '24 hours'
		ORDER BY created_at`, groupID)
	if err != nil {
		t.Fatalf("list reclaimable uploads: %v", err)
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan reclaimable upload: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read reclaimable uploads: %v", err)
	}
	return ids
}
