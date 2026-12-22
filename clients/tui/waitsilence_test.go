package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"mochiii/protocol"
)

// waitingModel is a model with a turn in flight that began ago, with nothing
// heard since.
func waitingModel(t *testing.T, ago time.Duration) chatModel {
	t.Helper()
	m := typeText(newTestModelWithRoot(realTempDir(t)), "create a login page")
	m, _ = pressEnter(m)
	if !m.turnInFlight() {
		t.Fatal("precondition: no turn in flight")
	}
	m.elapsed.began = time.Now().Add(-ago)
	return m
}

// THE OWNER'S RUN (2026-12-22): NVIDIA sent nothing for a minute and the panel
// said "Preparing the response" throughout. A silence is said, and how long.
//
// Neuter check: drop quietText from waitText and nothing is said.
func TestASilentProviderIsSaid(t *testing.T) {
	m := waitingModel(t, 25*time.Second)
	if got := m.waitText(); !strings.Contains(got, "waiting for the model provider — nothing received for 25s") {
		t.Errorf("a 25s silence is said as %q", got)
	}
	if got := waitingModel(t, 3*time.Second).waitText(); got != "" {
		t.Errorf("a 3s pause is said as %q", got)
	}
}

// Anything the daemon says ends the silence.
//
// Neuter check: drop noteHeard from Update and a reasoning piece does not end it.
func TestAnythingHeardEndsTheSilence(t *testing.T) {
	m := waitingModel(t, 25*time.Second)
	next, _ := m.Update(reasoningMsg{text: "let me think"})
	if got := next.(chatModel).waitText(); got != "" {
		t.Errorf("after the model said something, the panel still says %q", got)
	}
}

// A running tool is its own line: a silence while it runs is not the provider's.
func TestASilenceWhileAToolRunsIsNotSaid(t *testing.T) {
	m := waitingModel(t, 25*time.Second)
	m.liveSteps = []activityView{{state: activityRunning, verb: "Run", target: "npm test"}}
	if got := m.waitText(); got != "" {
		t.Errorf("a silence during a running tool is said as %q", got)
	}
}

// A FILE THE MODEL IS WRITING IS SAID where "Preparing the response" is, and is
// no step of the chat.
//
// Neuter check: drop the ToolWriting case from noteActivity and the word is a
// step line, not the panel's wait.
func TestAFileBeingWrittenIsSaidInThePanel(t *testing.T) {
	m := waitingModel(t, 2*time.Second)
	m.width, m.height = 100, 40
	turns := len(m.turns)
	next, _ := m.Update(toolActivityMsg{activity: protocol.ToolActivity{Phase: protocol.ToolPhaseStep,
		Tool: protocol.ToolWriting, Detail: "writing trpio/login.html · 4.2 KB"}})
	m = next.(chatModel)
	if got := m.waitText(); got != "writing trpio/login.html · 4.2 KB" {
		t.Errorf("the file being written is said as %q", got)
	}
	if len(m.liveSteps) != 0 || len(m.turns) != turns {
		t.Errorf("the word on a call being written was kept as a step: %d steps, %d turns", len(m.liveSteps), len(m.turns)-turns)
	}
	if panel := ansi.Strip(m.workPanel()); !strings.Contains(panel, "writing trpio/login.html") || strings.Contains(panel, panelNext) {
		t.Errorf("the panel does not show the file being written:\n%s", panel)
	}
	// The call made whole, its own line takes over.
	next, _ = m.Update(toolActivityMsg{activity: protocol.ToolActivity{CallID: "c1", Phase: protocol.ToolPhaseRequested,
		Server: "builtin", Tool: "propose_edit"}})
	if got := next.(chatModel).waitText(); got != "" {
		t.Errorf("after the call arrived the panel still says %q", got)
	}
}
