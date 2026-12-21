package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"mochiii/protocol"
)

// ONLY COLOUR IS ADDED to what Mochiii says itself: every line of /help, and
// the lines most likely to be misread, come out with the same characters.
func TestAReplysTextIsUnchangedByItsColours(t *testing.T) {
	for _, text := range []string{
		formatSlashHelp(), "", "\n\n", "/", "a / b", "  /connect show", "NOTE: /model (/help lists them)",
		"✓ Connected to NVIDIA (https://integrate.api.nvidia.com/v1).", "see /usr/bin and /mcp/servers.json, /tmp.",
		"⚠ Mochiii is not connected to GitHub. /github connect, then paste", "⠋ 你好 /help:",
	} {
		for _, role := range []turnRole{roleAssistant, roleSystem} {
			got := ansi.Strip(renderTurnBlock(turn{role: role, local: true, text: text}, 200))
			if want := text; strings.TrimPrefix(got, assistantLabel+"\n") != want {
				t.Errorf("drawn as %q, want %q", got, want)
			}
		}
	}
}

// A command is picked out only when it is one: not a path, not an address, not
// a word no command has.
func TestOnlyCommandsAreDrawnAsCommands(t *testing.T) {
	withColorProfile(t, termenv.ANSI256, func() {
		for line, want := range map[string][]string{
			"/connect changes it · /model switches": {"/connect", "/model"},
			"did you mean /connect? (/help lists)":  {"/connect", "/help"},
			"try /connect.":                         {"/connect"},
			"/model/x /mcp/servers.json /help.md":   nil,
			"/usr/bin and https://host/model":       nil,
			"/nosuchcommand":                        nil,
		} {
			out := inkLine(line, assistantStyle)
			for _, c := range want {
				if !strings.Contains(out, inkCommandStyle.Render(c)) {
					t.Errorf("%q: %s is not drawn as a command: %q", line, c, out)
				}
			}
			if n := strings.Count(out, "38;5;75m"); n != len(want) {
				t.Errorf("%q: %d commands drawn, want %d: %q", line, n, len(want), out)
			}
		}
	})
}

// Other people's text (/git, /search) is drawn as it came.
func TestOtherPeoplesTextIsNotInked(t *testing.T) {
	withColorProfile(t, termenv.ANSI256, func() {
		const text = "NOTE: run /connect\nsummary:"
		if got := renderTurnBlock(turn{role: roleAssistant, local: true, verbatim: true, text: text}, 80); got != renderPlainAnswer(text) {
			t.Errorf("drawn as %q", got)
		}
	})
}

// The report of a key that works says each thing once, one to a row.
func TestAWorkingKeysReportIsShort(t *testing.T) {
	r := protocol.ConnectResponse{Ok: true, Outcome: protocol.ConnectAccepted, APIBase: "https://integrate.api.nvidia.com/v1",
		Detail:    "NVIDIA answered a test request to qwen/qwen4-35b-a3b with this key",
		MaskedKey: "...6UMF (70 characters)", InUse: true, Model: "qwen/qwen4-35b-a3b", ModelTested: true, ModelCount: 14}
	want := "✓ Connected to NVIDIA (https://integrate.api.nvidia.com/v1).\n" +
		"  Key ...6UMF (70 characters) is in use now — no restart needed.\n" +
		"  Ready — prompts go to qwen/qwen4-35b-a3b.\n" +
		"  14 models are available: /model lists them, /model <name> switches."
	if got := formatConnectResult(connectResultMsg{resp: r}, ""); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// What the provider said is kept when it says more than that.
	r.Detail = "the key has $4.10 of its limit left"
	if got := formatConnectResult(connectResultMsg{resp: r}, ""); !strings.Contains(got, "\n  The key has $4.10 of its limit left\n") {
		t.Errorf("the provider's own words were dropped:\n%s", got)
	}
	// And a key that is not the one being sent gets no tick.
	r.InUse = false
	if got := formatConnectResult(connectResultMsg{resp: r}, ""); strings.Contains(got, "✓") {
		t.Errorf("a key that is not in use is ticked:\n%s", got)
	}
}

// A summary uses the room there is, and the popup still fits its window.
func TestThePopupUsesTheRoomItHas(t *testing.T) {
	for width, want := range map[int]int{40: 50, 72: 50, 100: 78, 120: 96, 200: 96} {
		m := newTestModel()
		m.width = width
		if got := m.slashSummaryCols(); got != want {
			t.Errorf("at %d columns a summary gets %d, want %d", width, got, want)
		}
	}
}
