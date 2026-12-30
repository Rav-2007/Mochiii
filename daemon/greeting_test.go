package main

import (
	"strings"
	"testing"
	"time"
)

// EACH KIND OF GREETING IS ASKED FOR AS WHAT IT IS (greeting.go).
func TestAGreetingIsToldApart(t *testing.T) {
	for prompt, want := range map[string]greetingKind{
		"hi": greetingHello, "heyyy": greetingHello, "good morning": greetingHello, "hello mochiii": greetingHello,
		"how are you": greetingHello, "what's up": greetingHello,
		"thanks!": greetingThanks, "thank you so much": greetingThanks, "ty": greetingThanks,
		"bye": greetingBye, "good night": greetingBye, "see you later": greetingBye, "gn": greetingBye,
	} {
		if !isGreetingOnly(prompt) {
			t.Fatalf("%q is not a greeting; this test is about ones that are", prompt)
		}
		if got := greetingKindOf(prompt); got != want {
			t.Errorf("greetingKindOf(%q) = %v, want %v", prompt, got, want)
		}
	}
}

// TWO GREETINGS IN A ROW ARE NEVER ASKED FOR THE SAME WAY, and in time every
// angle is used (owner: "not the repetitive things").
//
// Neuter check: drop nextGreetingAngle's loop.
func TestNoTwoGreetingsInARowAreAskedForAlike(t *testing.T) {
	s := &Server{}
	for kind, angles := range greetingAngles {
		used, last := map[string]bool{}, ""
		for range 400 {
			angle := s.nextGreetingAngle(kind)
			if angle == last {
				t.Fatalf("kind %v: %q twice in a row", kind, angle)
			}
			used[angle], last = true, angle
		}
		if len(used) != len(angles) {
			t.Errorf("kind %v: %d of %d angles used", kind, len(used), len(angles))
		}
	}
}

// Mochiii says who it is when a chat opens, and not at every hello after.
func TestAGreetingIntroducesMochiiiOnce(t *testing.T) {
	at := time.Date(2026, 12, 30, 9, 0, 0, 0, time.Local)
	first := greetingPrompt(greetingHello, true, "ANGLE", at)
	later := greetingPrompt(greetingHello, false, "ANGLE", at)
	for _, want := range []string{"ANGLE", "morning", "say that you are Mochiii", "emoji are welcome", "Never use a stock line"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first greeting's prompt lacks %q:\n%s", want, first)
		}
	}
	if strings.Contains(later, "say that you are Mochiii") || !strings.Contains(later, "do not introduce yourself again") {
		t.Errorf("a later greeting introduces Mochiii again:\n%s", later)
	}
	for _, kind := range []greetingKind{greetingThanks, greetingBye} {
		if p := greetingPrompt(kind, true, "ANGLE", at); strings.Contains(p, "what you can do") {
			t.Errorf("kind %v lists what Mochiii can do:\n%s", kind, p)
		}
	}
}

// Emoji are for chatting: the rule that allows them names what they stay out of.
func TestEmojiAreForChattingOnly(t *testing.T) {
	_, rule, ok := strings.Cut(defaultSystemPrompt, "When the user is just chatting")
	if !ok {
		t.Fatal("the system prompt has no rule for casual chat")
	}
	rule, _, _ = strings.Cut(rule, "\n\n")
	for _, want := range []string{"emoji", "Keep emoji out of everything else", "code", "documents", "commit"} {
		if !strings.Contains(rule, want) {
			t.Errorf("the rule for casual chat lacks %q:\n%s", want, rule)
		}
	}
}
