package storage

// Avatars are stored as base64 data URLs on the row that owns them, and every
// list query repeats the owner's avatar on each row it returns. Nothing bounded
// that: a thread of 500 comments, or a feed of 100 posts, could carry hundreds
// of megabytes of avatar data in one response — assembled in memory before any
// of it reached the wire, on a host with far less memory than that. It needed
// no attacker, only one talkative author, whose avatar was copied onto every
// comment they wrote.
//
// listAvatarBudgetBytes is how much avatar data one list response may carry.
// It sits far above any real thread (a compressed avatar is tens of kilobytes)
// and far below what would threaten the host. Rows past the budget come back
// without an avatar, which clients already render as the owner's initials.
const listAvatarBudgetBytes = 4 << 20

// avatarBudget hands out avatar data while a response still has room for it.
// Use newAvatarBudget per response, never across responses.
type avatarBudget struct {
	left  int
	owned map[string]string
}

func newAvatarBudget() *avatarBudget {
	return &avatarBudget{left: listAvatarBudgetBytes, owned: map[string]string{}}
}

// take returns avatar for ownerID while the budget allows it, and "" once it
// does not. Rows that repeat an owner share that owner's single string rather
// than the copy the database driver scanned for each row, so the response holds
// one copy per owner instead of one per row.
func (b *avatarBudget) take(ownerID, avatar string) string {
	if avatar == "" {
		return ""
	}
	if shared, seen := b.owned[ownerID]; seen {
		avatar = shared
	}
	if avatar == "" || len(avatar) > b.left {
		b.owned[ownerID] = ""
		return ""
	}
	b.left -= len(avatar)
	b.owned[ownerID] = avatar
	return avatar
}
