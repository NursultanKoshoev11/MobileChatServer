package e2e_test

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"testing"
)

// An avatar is a base64 data URL carried on every row that mentions its owner,
// so one talkative author used to multiply theirs across a whole thread: 500
// comments could mean hundreds of megabytes assembled in memory for a single
// response. These tests pin the two bounds that stop it — a cap on the avatar
// itself, and a cap on how much avatar data one response may carry.

// maxAvatarUpload matches the server's own limit (service.maxAvatarBytes).
const maxAvatarUpload = 192 * 1024

func setLargeAvatar(t *testing.T, u *user, decodedBytes int) {
	t.Helper()
	// The server sniffs magic bytes, so a PNG signature plus padding is enough.
	payload := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte{0x7f}, decodedBytes-8)...)
	u.mustDo(http.StatusOK, http.MethodPut, "/api/me/avatar",
		map[string]string{"avatar_data": "data:image/png;base64," + base64.StdEncoding.EncodeToString(payload)})
}

func TestE2EAvatarUploadIsCapped(t *testing.T) {
	a := newAPI(t)
	u := a.newUser("Avatar User")

	setLargeAvatar(t, u, maxAvatarUpload)

	oversized := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte{0x7f}, maxAvatarUpload+1)...)
	res := u.do(http.MethodPut, "/api/me/avatar",
		map[string]string{"avatar_data": "data:image/png;base64," + base64.StdEncoding.EncodeToString(oversized)})
	if res.Status != http.StatusBadRequest {
		t.Fatalf("an avatar over the cap should be refused: %d %s", res.Status, res.str())
	}
}

// The response for a long thread must stay bounded no matter how often one
// author appears in it.
func TestE2ECommentListAvatarPayloadIsBounded(t *testing.T) {
	a := newAPI(t)
	admin := a.platformAdmin()
	author := a.newUser("Chatty Author")
	group := createOwnedGroup(t, author, admin, "Avatar payload group "+uniqueSuffix())
	requestID := createRequest(t, author, group.ID, "Avatar payload request", "discussion")

	setLargeAvatar(t, author, maxAvatarUpload)

	// Enough comments that the untouched code would have repeated the avatar
	// well past the budget (4 MB of avatar data, ~262 KB per copy once base64).
	const comments = 32
	for i := 0; i < comments; i++ {
		createComment(t, author, requestID, "comment body")
	}

	res := author.mustDo(http.StatusOK, http.MethodGet, "/api/requests/"+requestID+"/comments", nil)
	var listed []struct {
		ID               string `json:"id"`
		AuthorAvatarData string `json:"author_avatar_data"`
	}
	res.json(t, &listed)
	if len(listed) != comments {
		t.Fatalf("expected %d comments, got %d", comments, len(listed))
	}

	avatarBytes := 0
	withAvatar := 0
	for _, comment := range listed {
		avatarBytes += len(comment.AuthorAvatarData)
		if comment.AuthorAvatarData != "" {
			withAvatar++
		}
	}
	// 4 MB is the server's budget; allow one avatar of slack for the row that
	// crosses it.
	const budget = 4 << 20
	if avatarBytes > budget {
		t.Fatalf("comment list carried %d bytes of avatar data, over the %d byte budget", avatarBytes, budget)
	}
	if withAvatar == 0 {
		t.Fatal("the first comments should still carry the author's avatar")
	}
	if withAvatar == len(listed) {
		t.Fatalf("all %d rows carried the avatar, so nothing bounded the response", len(listed))
	}
	if len(res.Body) > budget+(1<<20) {
		t.Fatalf("comment list response was %d bytes, which is not bounded", len(res.Body))
	}
}
