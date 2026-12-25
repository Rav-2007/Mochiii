package tui

import (
	"testing"

	"mochiii/protocol"
)

// --task task IS THE PLAIN LONG TASK, as /task is in the chat: a headless run
// can start it as it starts /fix, and the daemon is asked for mode "task".
// (Round 18 runs its single-agent arm this way: docs/SWARM_DESIGN.md.)
func TestAHeadlessRunCanBeAPlainLongTask(t *testing.T) {
	o, err := parseHeadlessFlags(headlessFlags{allow: "edit,run", output: "json", task: "task"})
	if err != nil || o.task != modeTask {
		t.Fatalf("--task task: %+v, %v", o, err)
	}
	root := realTempDir(t)
	writeTempFile(t, root, "a.txt", "helo\n")
	answers := make(chan protocol.ToolApprovalResponse, 1)
	_, req := headlessDaemon(t, []string{protocol.FeatureUnattended}, aRunThatAsksToBuildThenProposesAnEdit(answers))
	runInto(t, root, o)
	if p := <-req; p.Mode != modeTask {
		t.Errorf("the daemon was asked for mode %q", p.Mode)
	}
}
