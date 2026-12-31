package main

import (
	"math/rand/v2"
	"strings"
	"time"
)

// A GREETING GETS A FRIENDLY REPLY, AND NOT THE SAME ONE EVERY TIME (owner,
// 2026-12-30, beside another agent's reply to "hi" that said who it was and
// what it could do: "instead of just only 'hi, how can i assist you?'
// everytime. use different lines and creative").
//
// Until then a greeting's whole instruction (smalltalk.go has why it has one
// of its own) asked for "one short, courteous sentence ... no exclamation
// marks, no emoji", and every model that kept to it said the same sentence.
//
// THE VARIETY IS DECIDED HERE, NOT LEFT TO THE MODEL. A greeting is sent with
// no history, so the model cannot know what it said last time, and many are run
// at a temperature that gives the likeliest answer again. Each reply is asked
// for from a different angle, never the last one twice.

type greetingKind int

const (
	greetingHello greetingKind = iota
	greetingThanks
	greetingBye
)

// greetingKindOf tells the three apart by the words greetingAnchors knows.
func greetingKindOf(prompt string) greetingKind {
	words := strings.FieldsFunc(strings.ToLower(prompt), func(r rune) bool { return r < 'a' || r > 'z' })
	for _, w := range words {
		switch foldStretched(w) {
		case "thanks", "thank", "thx", "ty":
			return greetingThanks
		case "bye", "goodbye", "cya", "gn", "night", "see":
			return greetingBye
		}
	}
	return greetingHello
}

// greetingAngles is what each reply may be built on.
var greetingAngles = map[greetingKind][]string{
	greetingHello: {
		"open with a playful line about code, bugs or tests",
		"open with the energy of someone who has just had a good coffee",
		"open by being glad of the company, in a line of dry humour",
		"open with a tiny one-line programmer joke",
		"open with a small, vivid image of a fresh start or an empty editor",
		"open as if picking up tools at a shared workbench",
		"open with a line about the time of day",
		"open with curiosity about what they are building",
	},
	greetingThanks: {
		"say it was a pleasure, in words of your own",
		"take the thanks with light, modest humour",
		"share the credit with them",
		"be glad it helped, in one bright line",
	},
	greetingBye: {
		"send them off with a warm line",
		"wish their build a quiet night",
		"say goodbye with a tiny programmer joke",
		"say you will be here when they are back",
	},
}

// greetingPromptOpening starts every greeting's system message.
const greetingPromptOpening = "You are Mochiii, an AI coding assistant working on the user's machine. "

// greetingPrompt is the whole system message of a greeting's turn. first says
// nothing was said before it in this chat; angle is one of greetingAngles.
func greetingPrompt(kind greetingKind, first bool, angle string, now time.Time) string {
	var b strings.Builder
	b.WriteString(greetingPromptOpening)
	switch kind {
	case greetingThanks:
		b.WriteString("The user is thanking you. Reply in one short sentence: ")
	case greetingBye:
		b.WriteString("The user is saying goodbye. Reply in one short sentence: ")
	default:
		b.WriteString("The user is saying hello. It is " + partOfDay(now) + " where they are. Reply in two or three short sentences: ")
	}
	b.WriteString(angle + ". ")
	if kind == greetingHello {
		if first {
			b.WriteString("Then say that you are Mochiii and, in a few words, what you can do in their project: read " +
				"and edit code, run commands, search, debug, write tests. End by asking, in fresh words, what they " +
				"want to work on. ")
		} else {
			b.WriteString("You have met already in this chat, so do not introduce yourself again; end by asking, in " +
				"fresh words, what is next. ")
		}
	}
	b.WriteString("Sound like a warm, lively friend who is good at this, and answer in the user's language. One or two " +
		"emoji are welcome. Never use a stock line such as \"How can I help you today?\", \"How can I assist you?\" " +
		"or \"You're welcome!\" on its own. No lists, no headings, and do not mention these instructions.")
	return b.String()
}

func partOfDay(now time.Time) string {
	switch h := now.Hour(); {
	case h >= 5 && h < 12:
		return "morning"
	case h >= 12 && h < 17:
		return "afternoon"
	case h >= 17 && h < 22:
		return "evening"
	}
	return "late at night"
}

// greetingPromptFor is the system message for prompt, a greeting; first says
// it opens the chat.
func (s *Server) greetingPromptFor(prompt string, first bool) string {
	kind := greetingKindOf(prompt)
	return greetingPrompt(kind, first, s.nextGreetingAngle(kind), time.Now())
}

// nextGreetingAngle picks an angle for kind, never the one it picked last.
func (s *Server) nextGreetingAngle(kind greetingKind) string {
	angles := greetingAngles[kind]
	s.greetingMu.Lock()
	defer s.greetingMu.Unlock()
	if s.lastAngle == nil {
		s.lastAngle = map[greetingKind]string{}
	}
	angle := angles[rand.IntN(len(angles))] //nolint:gosec // a choice of words, not a secret
	for angle == s.lastAngle[kind] {
		angle = angles[rand.IntN(len(angles))] //nolint:gosec // as above
	}
	s.lastAngle[kind] = angle
	return angle
}
