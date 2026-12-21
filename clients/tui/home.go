package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// WHAT THE FIRST SCREEN SHOWS ROUND THE LOTUS AND THE PROMPT (owner, 2026-12-20,
// with a picture of a window: "change the terminal interface into something like
// this"): a bar at the top, a greeting and the recent chats. welcome.go lays them
// out.
//
// LESS OF IT SINCE THE SAME DAY. The first version had the picture's card of
// tips, sparks, headings, chips in the prompt's box and an edge from pink to
// blue, and the owner found it heavy: "make it look professional and minimalism".
// So nothing is said twice, what has nothing to say is not drawn, and the colour
// is the lotus's pink -- on the lotus, the user's name and the prompt's ➤ -- and the
// edge of the prompt, which came back with the navy ground (ground.go).
//
// EVERYTHING SAID IS TRUE WHEN IT IS SAID. The provider is the daemon's answer to
// what it is sending to, as under the prompt of a chat, and not before it has
// answered; the chats listed are the ones /history lists.

// homeState is what the first screen needs that the chat does not have already.
type homeState struct {
	// firstTime is a launch that opened on the setup, with no key stored: there
	// is nothing to welcome anybody back to.
	firstTime bool
	// recent are the newest saved chats of this project, worded when they
	// arrived, so drawing them asks nobody the time.
	recent []recentChat
}

type recentChat struct{ title, when string }

const (
	homeRecentMax = 3
	// homeBarRows is the bar. It is drawn in a window of at least
	// homeBarMinHeight by homeBarMinWidth: under that its row is worth more to
	// what is below.
	homeBarRows      = 1
	homeBarMinHeight = 18
	homeBarMinWidth  = 50
)

var homeNameStyle = lipgloss.NewStyle().Foreground(colorPink).Bold(true)

// homeBarShown depends on the window's size ALONE, like the rows under the
// prompt, which leave to the bar what it says (withStatusLine).
func (m chatModel) homeBarShown() bool {
	return m.height >= homeBarMinHeight && m.width >= homeBarMinWidth
}

// homeBar is the top of the window: the program and its version, the project,
// and at the right end who prompts go to -- with the model, where it fits.
func (m chatModel) homeBar() string {
	left := " " + assistantStyle.Render(brandName) + statusLineStyle.Render(" "+versionLabel(Version)+" · ") + m.repoLabel()
	right := m.homeConnection()
	if model := oneCleanLine(m.statusModel()); model != "" && m.conn.providerName() != "" {
		with := right + statusLineStyle.Render(" · "+ansi.Truncate(model, 40, "…"))
		if lipgloss.Width(left)+whoamiGap+lipgloss.Width(with)+rightEdgeGap <= m.width {
			right = with
		}
	}
	room := m.width - lipgloss.Width(right) - whoamiGap - rightEdgeGap
	return padToWidth(padToWidth(left, max(room, 0))+strings.Repeat(" ", whoamiGap)+right, m.width)
}

// versionLabel is the version as the bar writes it: "v1.6.3", and a local build
// by its own word.
func versionLabel(v string) string {
	if v != "" && v[0] >= '0' && v[0] <= '9' {
		return "v" + v
	}
	return v
}

// homeConnection says who prompts go to, as the model line does under a chat's
// prompt (statusLine), and like it nothing while the answer is not known.
func (m chatModel) homeConnection() string {
	provider := m.conn.providerName()
	switch {
	case provider != "":
		said := ansi.Truncate(sanitizeText(provider), 24, "…")
		if label := localModeLabel(m.conn.connectedBase()); label != "" {
			said += " · " + label
		}
		return inkGoodStyle.Render("●") + statusLineStyle.Render(" "+said)
	case m.conn.inForceKnown():
		return inkNoteStyle.Render("○") + statusLineStyle.Render(" No provider · ") + assistantStyle.Render("/connect")
	}
	return ""
}

// homeGreeting is the line under the lotus.
func (m chatModel) homeGreeting(w int) []string {
	hello := "Welcome back"
	if m.home.firstTime {
		hello = "Welcome"
	}
	line := welcomeTitleStyle.Render(hello)
	// The account's name, as the keys line has it (whoami.go): only when the
	// label holds both halves, since one alone may be the machine's.
	if name, _, both := strings.Cut(m.whoami, "@"); both && name != "" {
		line = welcomeTitleStyle.Render(hello+", ") + homeNameStyle.Render(name)
	}
	return []string{centred(line, w)}
}

// homeRecent is the project's newest saved chats and how long ago each was: no
// row at all when there are none.
func (m chatModel) homeRecent(w int) []string {
	rows := make([]string, 0, len(m.home.recent))
	for _, c := range m.home.recent {
		when := statusLineStyle.Render(c.when)
		rows = append(rows, padToWidth(assistantStyle.Render(c.title), max(w-lipgloss.Width(when)-whoamiGap, 0))+strings.Repeat(" ", whoamiGap)+when)
	}
	return rows
}

// homeLotus is the lotus, centred in w columns.
func homeLotus(w int) []string {
	rows := strings.Split(renderLogo(), "\n")
	for i, r := range rows {
		rows[i] = centred(r, w)
	}
	return rows
}

// homeHints are what can be typed, at the right end of the row under the prompt:
// the first that fits beside what that row says.
var homeHints = [...]string{"/ commands · @ files · /help", "/ commands · /help", "/help"}

// homeRow is the one row under the first screen's prompt: whether auto-approve is
// on, and what can be typed -- or help, when it is a question waiting for a key
// and not the list of keys, which the chat has. The bar says the rest of what is
// under a chat's prompt. It starts and ends where the text in the box does.
func (m chatModel) homeRow(help string) string {
	const in = promptBoxSides / 2
	indent := strings.Repeat(" ", in)
	if help != renderKeys(helpText) {
		return indent + ansi.Truncate(help, max(m.width-2*in, 1), "…")
	}
	auto := autoOffStyle.Render(autoOffText)
	if m.autoApprove {
		auto = m.autoRow()
	}
	auto = ansi.Truncate(auto, max(m.width-2*in, 1), "…")
	for _, hint := range homeHints {
		if gap := m.width - 2*in - lipgloss.Width(auto) - lipgloss.Width(hint); gap >= whoamiGap {
			return indent + auto + strings.Repeat(" ", gap) + statusLineStyle.Render(hint)
		}
	}
	return indent + auto
}

// centred is a row w columns wide with s at its centre.
func centred(s string, w int) string {
	return padToWidth(lipgloss.PlaceHorizontal(w, lipgloss.Center, s), w)
}

// recentChatsMsg is the daemon's list of saved chats, for the first screen.
type recentChatsMsg struct {
	entries []protocol.HistoryEntry
	now     time.Time
}

// recentChatsCmd asks for them once, when the first screen opens.
func (m chatModel) recentChatsCmd() tea.Cmd {
	if !m.inline.welcome {
		return nil
	}
	client, req := m.clientName, protocol.HistoryRequest{Action: protocol.HistoryList, Workspace: m.workspaceRoot, Spec: m.activeSpec}
	return func() tea.Msg {
		resp, err := sendHistory(client, req)
		if err != nil || resp.Error != "" {
			return nil // the list is a convenience; /history says what is wrong
		}
		return recentChatsMsg{entries: resp.Entries, now: time.Now()}
	}
}

// handleRecentChats keeps the newest few, in the order /history lists them.
func (m chatModel) handleRecentChats(msg recentChatsMsg) (tea.Model, tea.Cmd) {
	m.home.recent = nil
	for _, e := range msg.entries {
		title := oneCleanLine(e.Title)
		if e.Current || title == "" || len(m.home.recent) == homeRecentMax {
			continue
		}
		m.home.recent = append(m.home.recent, recentChat{title: title, when: chatWhen(e, msg.now)})
	}
	return m, nil
}
