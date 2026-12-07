package moderation

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRuleCheckerBlocksPlainKyrgyzAdvertising(t *testing.T) {
	checker := NewRuleChecker()
	decision := checker.Check(Input{Body: "тоок сатылат"})
	if decision.Action != ActionBlock {
		t.Fatalf("expected block, got %s", decision.Action)
	}
}

func TestRuleCheckerAllowsNormalKyrgyzText(t *testing.T) {
	checker := NewRuleChecker()
	decision := checker.Check(Input{Body: "Саламатсызбы, айылдагы парк боюнча сунуш бар."})
	if decision.Action != ActionAllow {
		t.Fatalf("expected allow, got %s reasons=%v", decision.Action, decision.Reasons)
	}
}

func TestRuleCheckerBlocksProhibitedKeyword(t *testing.T) {
	checker := NewRuleChecker()
	decision := checker.Check(Input{Body: "18+ promo"})
	if decision.Action != ActionBlock {
		t.Fatalf("expected block, got %s reasons=%v", decision.Action, decision.Reasons)
	}
}

func TestRuleCheckerReviewsSuspiciousButNonProhibitedText(t *testing.T) {
	checker := NewRuleChecker()
	decision := checker.Check(Input{Body: "OOOOOOOOO check this please"})
	if decision.Action != ActionReview {
		t.Fatalf("expected review, got %s reasons=%v", decision.Action, decision.Reasons)
	}
}

// The production queue held two comments of 7 and 8 characters for 144 days,
// flagged repeated_characters: on its own a run of one character is emphasis,
// not spam.
func TestRulesDoNotHoldShortEmphasisForReview(t *testing.T) {
	for _, text := range []string{
		"ооооооо",
		"))))))))",
		"Дааааааа",
		"!!!!!!!!",
		strings.Repeat("о", 30),
	} {
		if d := NewRuleChecker().Check(Input{Body: text}); d.Action != ActionAllow {
			t.Errorf("%q is emphasis and should pass, got %s %v", text, d.Action, d.Reasons)
		}
	}
}

// The same run with a sentence attached is padding, and still goes to review.
func TestRulesStillHoldRepeatPaddingInsideText(t *testing.T) {
	for _, text := range []string{
		"OOOOOOOOO check this please",
		"здравствуйте ааааааааа посмотрите пожалуйста",
		strings.Repeat("ы", 12) + " когда починят воду на улице",
	} {
		d := NewRuleChecker().Check(Input{Body: text})
		if d.Action == ActionAllow {
			t.Errorf("%q pads text and should be reviewed, got allow", text)
			continue
		}
		found := false
		for _, r := range d.Reasons {
			if r == "repeated_characters" {
				found = true
			}
		}
		if !found {
			t.Errorf("%q: expected repeated_characters among %v", text, d.Reasons)
		}
	}
}

// Both constants at their boundaries, so neither can drift unnoticed.
func TestRepeatedRunBoundaries(t *testing.T) {
	// Context has to be varied text, not another run, or it would itself
	// become the longest run.
	varied := "абвгдежзиклмноп"
	context := varied[:0]
	for utf8.RuneCountInString(context) < repeatedRuneMinContext {
		context += string([]rune(varied)[utf8.RuneCountInString(context)])
	}

	atLimit := strings.Repeat("о", repeatedRuneLimit) + context
	if d := NewRuleChecker().Check(Input{Body: atLimit}); d.Action == ActionAllow {
		t.Errorf("a run of %d with %d runes of context should be reviewed", repeatedRuneLimit, repeatedRuneMinContext)
	}

	underLimit := strings.Repeat("о", repeatedRuneLimit-1) + context
	if d := NewRuleChecker().Check(Input{Body: underLimit}); d.Action != ActionAllow {
		t.Errorf("a run of %d is under the limit and should pass, got %v", repeatedRuneLimit-1, d.Reasons)
	}

	shortContext := string([]rune(context)[:repeatedRuneMinContext-1])
	underContext := strings.Repeat("о", repeatedRuneLimit) + shortContext
	if d := NewRuleChecker().Check(Input{Body: underContext}); d.Action != ActionAllow {
		t.Errorf("a run with only %d runes of context is emphasis and should pass, got %v", repeatedRuneMinContext-1, d.Reasons)
	}
}

func TestLongestRepeatedRunIgnoresSpaces(t *testing.T) {
	if got := longestRepeatedRun("аа   аа"); got != 2 {
		t.Fatalf("spaces must not join runs: got %d, want 2", got)
	}
	if got := longestRepeatedRun(""); got != 0 {
		t.Fatalf("empty string: got %d, want 0", got)
	}
}
