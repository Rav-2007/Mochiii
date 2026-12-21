package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"mochiii/protocol"
)

// homeModel is a chat on its first screen, in a window of this size.
func homeModel(t *testing.T, w, h int) chatModel {
	t.Helper()
	defer func(was []string) { startNotes = was }(startNotes)
	startNotes = nil // another test's
	m := newChatModel("test-client", "/p/Neww", "/p/Neww", nil)
	m.inline.on, m.whoami = true, "tomas@box"
	openInline(&m, &strings.Builder{}, false)
	m.conn = connInfo{known: true, resp: nvidiaInForce(t)}
	m, _ = step(t, m, tea.WindowSizeMsg{Width: w, Height: h})
	if !m.welcoming() {
		t.Fatal("the first screen is not up")
	}
	return m
}

// homeKeys is the end of the row under the first screen's prompt: that the screen
// is up, and waiting for something typed.
var homeKeys = homeHints[0]

// THE SCREEN THE OWNER ASKED FOR (2026-12-20, with a picture, and then "make it
// look professional and minimalism"): the bar, the lotus, the greeting by name,
// the recent chats, the prompt, and one row under it, in that order and with
// nothing else on it.
//
// Neuter checks: drop a part from welcomeMiddle's first arrangement, or the bar
// from welcomeScreen -- its row is not found. Return the chat's rows from
// withStatusLine -- there is a row too many.
func TestTheFirstScreenIsLaidOutLikeAWindow(t *testing.T) {
	m := homeModel(t, 120, 40)
	m.home.recent = []recentChat{{"fix the retry", "2m ago"}, {"rename it", "yesterday"}}
	var said []string
	for _, l := range strings.Split(plain(m.View()), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			said = append(said, l)
		}
	}
	rule := func(a, b string) string { return a + strings.Repeat(promptRule, m.welcomeWidth()-2) + b }
	want := []string{brandName + " " + versionLabel(Version) + " · Neww ● NVIDIA · z-ai/glm-5.3"}
	for _, l := range strings.Split(lotusLogo, "\n") {
		want = append(want, strings.Join(strings.Fields(l), " "))
	}
	want = append(want, "Welcome back, tomas", "fix the retry 2m ago", "rename it yesterday",
		rule("╭", "╮"), promptSide+" "+promptMark+" "+defaultInputPlaceholder+" "+promptSide, rule("╰", "╯"),
		"auto-approve off (ctrl+space) "+homeKeys)
	if got := strings.Join(said, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("the first screen reads:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

// One column: the chats start and end where the prompt's box does, whatever the
// window's width.
//
// Neuter check: lay welcomeScreen's middle out in 76 columns -- the chats are inside the box.
func TestTheFirstScreenIsOneColumn(t *testing.T) {
	for _, w := range []int{60, 80, 100, 120, 184} {
		m := homeModel(t, w, 40)
		m.home.recent = []recentChat{{"fix the retry", "2m ago"}}
		var chat, box [2]int
		for _, l := range strings.Split(plain(m.View()), "\n") {
			ends := [2]int{lipgloss.Width(l) - lipgloss.Width(strings.TrimLeft(l, " ")), lipgloss.Width(strings.TrimRight(l, " "))}
			switch {
			case strings.Contains(l, "fix the retry"):
				chat = ends
			case strings.Contains(l, "╭"):
				box = ends
			}
		}
		if chat != box || box[1]-box[0] != m.welcomeWidth() {
			t.Errorf("at %d columns the chats are at %v and the box at %v", w, chat, box)
		}
	}
}

// The row under the prompt gives way to a question that waits for a key, and what
// can be typed gives way to auto-approve, whole or not at all.
//
// Neuter check: drop the help test from homeRow -- ctrl+c quits with nothing said.
func TestTheRowUnderTheFirstPrompt(t *testing.T) {
	last := func(m chatModel) string {
		lines := strings.Split(plain(m.View()), "\n")
		return strings.TrimSpace(lines[len(lines)-1])
	}
	m := homeModel(t, 120, 40)
	m.quitArmed = true
	if got := last(m); got != quitConfirmHelpText {
		t.Errorf("with ctrl+c pressed once the row reads %q", got)
	}
	for w := homeBarMinWidth; w <= 120; w++ {
		for _, on := range []bool{false, true} {
			m := homeModel(t, w, 40)
			m.autoApprove = on
			got, whole := last(m), strings.HasSuffix(last(m), "(ctrl+space)")
			for _, hint := range homeHints {
				whole = whole || strings.HasSuffix(got, "  "+hint)
			}
			if !strings.Contains(got, "auto-approve") || !whole && !strings.HasSuffix(got, "…") {
				t.Errorf("at %d columns, auto %v: %q", w, on, got)
			}
		}
	}
}

// EXACTLY THE WINDOW, WHATEVER ITS SIZE: a row too many scrolls the top away, a
// column too many wraps. With the notes, the command list, and a long prompt.
//
// Neuter check: drop the room test in welcomeMiddle -- 24 rows come out as 40.
func TestTheFirstScreenIsTheSizeOfTheWindow(t *testing.T) {
	for _, typed := range []string{"", "/", strings.Repeat("a long question ", 40)} {
		for h := 6; h <= 50; h += 2 {
			for _, w := range []int{24, 43, 50, 80, 104, 200} {
				m := homeModel(t, w, h)
				for i := range 3 {
					m.appendTurn(turn{role: roleSystem, text: fmt.Sprintf("note %d: %s", i, foreignNote)})
				}
				m.inline.welcomeTurns = len(m.turns)
				if typed != "" { // the last key typed, the rest already there: the frame is measured on it
					m.input.SetValue(typed[:len(typed)-1])
					m.input.CursorEnd()
					m = typeText(m, typed[len(typed)-1:])
				}
				lines := strings.Split(m.View(), "\n")
				if len(lines) != h {
					t.Errorf("%dx%d typed %.5q: %d rows", w, h, typed, len(lines))
				}
				for i, l := range lines {
					if n := lipgloss.Width(l); n > w {
						t.Errorf("%dx%d typed %.5q: row %d is %d columns", w, h, typed, i, n)
					}
				}
			}
		}
	}
}

// Who prompts go to is the daemon's word: nothing before it has answered, and no
// provider is said as that, with the command that connects one.
func TestTheBarDoesNotGuessTheConnection(t *testing.T) {
	m := homeModel(t, 100, 30)
	m.conn = connInfo{}
	if got := plain(m.homeConnection()); got != "" {
		t.Errorf("before the daemon answered the bar says %q", got)
	}
	m.conn = connInfo{known: true, err: errDaemonPredatesHistory}
	if got := plain(m.homeConnection()); got != "" {
		t.Errorf("when the daemon could not be asked the bar says %q", got)
	}
	m.conn = connInfo{known: true}
	m.conn.resp.KeySource, m.conn.resp.ActiveAPIBase = protocol.KeySourceNone, "https://openrouter.ai/api/v1"
	if got := plain(m.homeConnection()); got != "○ No provider · /connect" {
		t.Errorf("with no key the bar says %q", got)
	}
}

// A first launch has nobody to welcome back; a label that may be the machine's
// name alone is not a person's.
func TestTheGreeting(t *testing.T) {
	m := homeModel(t, 100, 30)
	for _, c := range []struct {
		first     bool
		who, want string
	}{{false, "tomas@box", "Welcome back, tomas"}, {true, "tomas@box", "Welcome, tomas"}, {false, "box", "Welcome back"}, {true, "", "Welcome"}} {
		m.home.firstTime, m.whoami = c.first, c.who
		if got := strings.TrimSpace(plain(m.homeGreeting(76)[0])); got != c.want {
			t.Errorf("first=%v who=%q: %q, want %q", c.first, c.who, got, c.want)
		}
	}
	if !newChatModel("c", "/p", "/p", nil).withFirstRunSetup().home.firstTime {
		t.Error("a launch with no key is not a first time")
	}
}

// The newest saved chats, not the one on screen, at most three, each one clean
// line -- a title is the user's or a model's words.
func TestTheFirstScreenListsTheNewestChats(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	m := homeModel(t, 120, 44)
	m, _ = step(t, m, recentChatsMsg{now: now, entries: []protocol.HistoryEntry{
		{Current: true, Title: "on screen"},
		{ID: "a", Title: "fix\x1b[2J the\nretry", Ended: ago(2 * time.Minute)},
		{ID: "b", Title: strings.Repeat("long ", 60), Ended: ago(3 * time.Hour)},
		{ID: "c", Title: "third", Ended: ago(30 * time.Hour)},
		{ID: "d", Title: "fourth", Ended: ago(50 * time.Hour)},
	}})
	v := plain(m.View())
	for _, want := range []string{"fix the retry", "2m ago", "3h ago", "third", "yesterday"} {
		if !strings.Contains(v, want) {
			t.Errorf("the screen does not say %q:\n%s", want, v)
		}
	}
	for _, not := range []string{"on screen", "fourth"} {
		if strings.Contains(v, not) {
			t.Errorf("the screen says %q:\n%s", not, v)
		}
	}
	if !m.welcoming() || len(strings.Split(v, "\n")) != 44 {
		t.Error("the list ended the first screen or changed its height")
	}
}

// A PROMPT OF SEVERAL ROWS COPIES CLEAN (owner, 2026-12-14: "all prompt and
// anything inside must be copiable"): no side is drawn beside its rows, in the
// chat and on the first screen.
//
// Neuter check: drop `open` from promptBox -- every row carries a │.
func TestALongPromptHasNothingDrawnBesideIt(t *testing.T) {
	chat := newTestModel()
	for name, m := range map[string]chatModel{"first screen": homeModel(t, 100, 30), "chat": chat} {
		m = typeText(m, strings.Repeat("a long question ", 12))
		box := m.promptBoxInput()
		if n := len(strings.Split(box, "\n")); n < 4 {
			t.Fatalf("%s: the prompt did not wrap (%d rows)", name, n)
		}
		if strings.Contains(plain(box), promptSide) {
			t.Errorf("%s: a drag over these rows takes the box with it:\n%s", name, plain(box))
		}
	}
}

// Backspace still cuts a selection that took in the box's sides and the ➤.
func TestASelectionWithTheBoxsSidesIsFound(t *testing.T) {
	rs := []rune("the cat sat")
	for _, sel := range []string{"│ ➤ the cat sat            │", "➤ the cat sat   │", "the cat sat │\n"} {
		if s, e, ok := findSelection(rs, sel, 0, len(rs), 0); !ok || s != 0 || e != len(rs) {
			t.Errorf("%q: %d %d %v", sel, s, e, ok)
		}
	}
	if _, _, ok := findSelection(rs, "│", 0, len(rs), 0); ok {
		t.Error("a side alone was taken for a selection")
	}
}

// A label sits inside an edge of the same width or is left out.
func TestTheEdgesKeepTheirWidth(t *testing.T) {
	for w := 2; w < 150; w++ {
		for _, label := range []string{"", "↑ 3 more rows"} {
			quiet := w%2 == 0
			if got := lipgloss.Width(boxEdge(w, true, quiet, label)); got != w {
				t.Errorf("width %d, label %q: %d columns", w, label, got)
			}
		}
	}
}
