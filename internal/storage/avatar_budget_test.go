package storage

import (
	"strings"
	"testing"
	"unsafe"
)

func TestAvatarBudgetStopsHandingOutAvatarsOnceSpent(t *testing.T) {
	avatar := strings.Repeat("a", listAvatarBudgetBytes/2)
	budget := newAvatarBudget()

	if got := budget.take("U-1", avatar); got != avatar {
		t.Fatalf("first avatar: got %d bytes, want %d", len(got), len(avatar))
	}
	if got := budget.take("U-2", avatar); got != avatar {
		t.Fatalf("second avatar: got %d bytes, want %d", len(got), len(avatar))
	}
	if got := budget.take("U-3", avatar); got != "" {
		t.Fatalf("third avatar should not fit: got %d bytes", len(got))
	}
}

// One talkative author was the worst case: their avatar used to be copied onto
// every comment they wrote. The rows must still carry it, but share one copy.
func TestAvatarBudgetSharesOneCopyPerOwner(t *testing.T) {
	avatar := strings.Repeat("b", 1024)
	budget := newAvatarBudget()

	first := budget.take("U-1", avatar)
	second := budget.take("U-1", strings.Repeat("b", 1024))
	if first != avatar || second != avatar {
		t.Fatalf("both rows should carry the avatar, got %d and %d bytes", len(first), len(second))
	}
	if !sameString(first, second) {
		t.Fatal("rows of the same owner should share one string, not a copy each")
	}
}

func TestAvatarBudgetCountsEveryRowAgainstTheResponse(t *testing.T) {
	// Half the budget twice fits; a third row of the same owner does not, so
	// the bound holds however often one owner repeats.
	avatar := strings.Repeat("c", listAvatarBudgetBytes/2)
	budget := newAvatarBudget()

	for i := 0; i < 2; i++ {
		if got := budget.take("U-1", avatar); got == "" {
			t.Fatalf("row %d should still fit the budget", i)
		}
	}
	if got := budget.take("U-1", avatar); got != "" {
		t.Fatalf("third row of the same owner should be over budget, got %d bytes", len(got))
	}
}

func TestAvatarBudgetPassesEmptyAvatarsThrough(t *testing.T) {
	budget := newAvatarBudget()
	if got := budget.take("U-1", ""); got != "" {
		t.Fatalf("empty avatar should stay empty, got %q", got)
	}
	avatar := strings.Repeat("d", 16)
	if got := budget.take("U-2", avatar); got != avatar {
		t.Fatal("an owner without an avatar must not spend the budget")
	}
}

// A single avatar larger than the whole budget must not be handed out, and must
// not leave the budget in a state that hands out that owner's avatar later.
func TestAvatarBudgetRejectsAnAvatarLargerThanTheBudget(t *testing.T) {
	budget := newAvatarBudget()
	oversized := strings.Repeat("e", listAvatarBudgetBytes+1)
	if got := budget.take("U-1", oversized); got != "" {
		t.Fatalf("oversized avatar should be dropped, got %d bytes", len(got))
	}
	if got := budget.take("U-1", oversized); got != "" {
		t.Fatalf("oversized avatar should stay dropped, got %d bytes", len(got))
	}
	small := strings.Repeat("f", 16)
	if got := budget.take("U-2", small); got != small {
		t.Fatal("another owner should still get their avatar")
	}
}

// sameString reports whether two strings share their backing array, i.e. one is
// not a copy of the other. That sharing is the point of interning per owner:
// the response holds one avatar per owner instead of one per row.
func sameString(a, b string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	return unsafe.StringData(a) == unsafe.StringData(b)
}
