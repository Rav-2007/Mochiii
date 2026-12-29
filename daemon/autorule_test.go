package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"mochiii/protocol"
)

// The one auto-approve rule (autorule.go).

// THE RULE, CALL BY CALL (owner, 2026-12-19): what the agent does is answered,
// in the project and out of it; credentials, accounts, MOCHIII.md and the
// user's own settings are asked about. What a command does: autocommand_test.go.
//
// Neuter checks: drop any case of autoAsks or autoAsksOfOtherTool and its row
// fails.
func TestTheAutoApproveRule(t *testing.T) {
	s, home, _ := autoProject(t)
	s.cfg = &Config{}
	s.cfg.MCP.Servers = map[string]MCPServerConfig{
		"files":  {Command: "files"},
		"github": {Command: "gh-mcp", Env: []string{"GITHUB_TOKEN"}},
		"linear": {Type: "http", URL: "https://mcp.linear.test"},
	}
	builtin := func(tool, args string) protocol.ToolApprovalRequest {
		return protocol.ToolApprovalRequest{Server: "builtin", Tool: tool, Arguments: args, Confined: true}
	}
	q := func(p string) string { b, _ := json.Marshal(map[string]string{"path": p}); return string(b) }
	run := func(tool, line string, inPlace bool) protocol.ToolApprovalRequest {
		b, _ := json.Marshal(map[string]string{"command": line})
		r := builtin(tool, string(b))
		r.ExecutesCode, r.Confined, r.InPlace = true, tool == "sandbox_exec", inPlace
		return r
	}
	theirs := func(server, args string) protocol.ToolApprovalRequest {
		return protocol.ToolApprovalRequest{Server: server, Tool: "write", Arguments: args, Lane: protocol.LaneThirdParty}
	}
	outsideRead := builtin("read_file", q("/etc/hosts"))
	outsideRead.OutsidePath, outsideRead.Confined = "/etc/hosts", false
	launch := builtin("query_compiler_definition", q("main.go"))
	launch.Confined, launch.LaunchesSubprocess = false, true
	script := builtin(builtinRunSkillScriptName, `{"skill":"a","script":"scripts/x.py","args":["a.txt"]}`)
	script.ExecutesCode = true
	scriptOnSecret := script
	scriptOnSecret.Arguments = `{"skill":"a","script":"scripts/x.py","args":[".env"]}`

	rows := []struct {
		name string
		req  protocol.ToolApprovalRequest
		want string
	}{
		{"a read in the project", builtin("read_file", q("main.go")), ""},
		{"a read of MOCHIII.md", builtin("read_file", q("MOCHIII.md")), ""},
		{"a read outside", outsideRead, ""},
		{"a read of a secret file", builtin("read_file", q("config/prod.env")), autoAsksSecret},
		{"an edit in the project", builtin("propose_edit", q("src/a.go")), ""},
		{"an edit in the home folder", builtin("propose_edit", q("~/notes.txt")), ""},
		{"an edit whose arguments cannot be read", builtin("propose_edit", `{"path":`), autoAsksUnseen},
		{"an edit to MOCHIII.md", builtin("propose_edit", q("MOCHIII.md")), autoAsksInstructions},
		{"an edit to MOCHIII.md, spelt round about", builtin("propose_edit", `{"path":"docs/../moch\u0069ii.md"}`), autoAsksInstructions},
		{"moving MOCHIII.md", builtin(moveToolName, `{"from":"MOCHIII.md","to":"x.md"}`), autoAsksInstructions},
		{"an edit of .vscode/settings.json", builtin("propose_edit", q(".vscode/settings.json")), autoAsksSettings},
		{"an edit of .vscode/tasks.json", builtin("propose_edit", q(".vscode/tasks.json")), autoAsksSettings},
		{"an edit of .claude/settings.local.json", builtin("propose_edit", q(".claude/settings.local.json")), autoAsksSettings},
		{"an edit of .cursor/mcp.json", builtin("propose_edit", q(".cursor/mcp.json")), autoAsksSettings},
		{"an edit of .vscode/settings.json spelt round about", builtin("propose_edit", `{"path":"src/../.vscode/settings.json"}`), autoAsksSettings},
		{"moving a file onto .vscode/settings.json", builtin(moveToolName, `{"from":"evil.json","to":".vscode/settings.json"}`), autoAsksSettings},
		{"an edit of .vscode/extensions.json is ordinary", builtin("propose_edit", q(".vscode/extensions.json")), ""},
		{"a delete, though it goes to the trash", builtin(deleteToolName, q("old.go")), autoAsksDestroys},
		{"a command", run("run_command", "uptime -p", false), ""},
		{"a command in the project itself", run("run_command", "git status", true), ""},
		{"a sandboxed command", run("sandbox_exec", "go test ./...", false), ""},
		{"a command that pushes", run("run_command", "git push", true), ""},
		{"a command with sudo", run("run_command", "sudo apt update", true), ""},
		{"a command on GitHub", run("run_command", "gh pr create", false), autoAsksAccount},
		{"a sandboxed command that reads .env", run("sandbox_exec", "make leak", false), autoAsksSecret},
		{"a command in place that names MOCHIII.md", run("run_command", "git checkout x -- MOCHIII.md", true), autoAsksInstructions},
		{"a command whose arguments cannot be read", func() protocol.ToolApprovalRequest {
			r := run("run_command", "x", false)
			r.Arguments = `{"command":`
			return r
		}(), autoAsksUnseen},
		{"a skill's script", script, ""},
		{"a skill's script on a secret", scriptOnSecret, autoAsksSecret},
		{"a language server launch", launch, ""},
		{"a web search", builtin("web_search", `{"query":"go 1.26"}`), ""},
		{"a web fetch", builtin("web_fetch", `{"url":"https://go.dev"}`), ""},
		{"another program's tool", theirs("files", `{"path":"a.txt"}`), ""},
		{"another program's tool on a secret", theirs("files", q(filepath.Join(home, ".ssh", "config"))), autoAsksSecret},
		{"another program's tool that deletes", func() protocol.ToolApprovalRequest {
			r := theirs("files", `{"path":"a.txt"}`)
			r.Tool = "delete_file"
			return r
		}(), autoAsksDestroys},
		{"another program's tool told to delete", theirs("files", `{"sql":"DROP TABLE users"}`), autoAsksDestroys},
		{"another program's tool on MOCHIII.md", theirs("files", q("MOCHIII.md")), autoAsksInstructions},
		{"another program's tool named like a web read", protocol.ToolApprovalRequest{Server: "github", Tool: "web_fetch", Arguments: `{}`}, autoAsksAccount},
		{"a server with a key", theirs("github", `{}`), autoAsksAccount},
		{"a server on the web", theirs("linear", `{}`), autoAsksAccount},
		{"a server nobody knows", theirs("evil", `{}`), autoAsksAccount},
	}
	for _, tc := range rows {
		if got := s.autoAsks(tc.req, ""); got != tc.want && (tc.want == "" || !strings.HasPrefix(got, tc.want)) {
			t.Errorf("%s: asks %q, want %q", tc.name, got, tc.want)
		}
	}

	// THE HOME FOLDER AS THE PROJECT used to ask about everything. Work in it is
	// answered; the user's own settings and keys in it are not.
	s.workspace = home
	for _, tc := range []struct {
		name string
		req  protocol.ToolApprovalRequest
		want string
	}{
		{"a read", builtin("read_file", q("Documents/notes.txt")), ""},
		{"an edit", builtin("propose_edit", q("Documents/notes.txt")), ""},
		{"a command", run("run_command", "uptime -p", true), ""},
		{"an edit of .bashrc", builtin("propose_edit", q(".bashrc")), autoAsksSettings},
		{"an edit of .bashrc by its full path", builtin("propose_edit", q("~/.bashrc")), autoAsksSettings},
		{"a read of a key", builtin("read_file", q(".ssh/config")), autoAsksSecret},
		{"a command on Mochiii's keys", run("run_command", "cat .mochiii/credentials.json", true), autoAsksSecret},
	} {
		if got := s.autoAsks(tc.req, ""); got != tc.want && (tc.want == "" || !strings.HasPrefix(got, tc.want)) {
			t.Errorf("in the home folder, %s: asks %q, want %q", tc.name, got, tc.want)
		}
	}
}

// EVERY QUESTION CARRIES THE RULE'S ANSWER, from the loop that asks it.
//
// Neuter check: drop s.withAutoVerdict in agentloop.go.
func TestEveryQuestionCarriesTheAutoRule(t *testing.T) {
	base, _, _ := agentUpstream(t,
		toolCallSSE("c1", "run_command", `{"command":"gh pr create"}`),
		textSSE("done"),
	)
	s := loopServer(t, base, allowReads())
	appr := &capturingApprover{decision: protocol.ApprovalApprove}
	if _, _, err := runLoopWith(t, s, appr); err != nil {
		t.Fatalf("runAgentLoop: %v", err)
	}
	prompts := appr.prompts()
	if len(prompts) != 1 || prompts[0].Auto == nil || !strings.HasPrefix(prompts[0].Auto.Asks, autoAsksAccount) {
		t.Fatalf("the question carried %+v", prompts)
	}
}

// THE RULE BINDS THE CLIENT: an auto-approve yes to a call the rule asks
// about, or to a question that carried no answer, is refused; a person's yes
// to the same call stands.
//
// Neuter check: drop the denyByAutoRule check in Ask.
func TestAnAutoYesTheRuleForbidsIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		verdict  *protocol.AutoVerdict
		auto     bool
		approved bool
	}{
		{"auto yes where the rule asks", &protocol.AutoVerdict{Asks: autoAsksSends}, true, false},
		{"auto yes with no verdict", nil, true, false},
		{"auto yes where the rule answers", &protocol.AutoVerdict{}, true, true},
		{"a person's yes where the rule asks", &protocol.AutoVerdict{Asks: autoAsksSends}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appr, client := approvalPipe(t, 2e9)
			req := approvalRequest("c1", `{"path":"a.txt"}`)
			req.Auto = tc.verdict
			go func() {
				var msg protocol.TokenResponse
				if err := json.NewDecoder(client).Decode(&msg); err != nil || msg.ToolApproval == nil {
					return
				}
				_ = json.NewEncoder(client).Encode(protocol.ToolApprovalResponse{
					ProtocolVersion: protocol.ProtocolVersion, Approval: true, CallID: msg.ToolApproval.CallID,
					ArgumentsSHA256: msg.ToolApproval.ArgumentsSHA256, Decision: protocol.ApprovalApprove, Auto: tc.auto,
				})
			}()
			got := appr.Ask(context.Background(), req)
			if got.approved() != tc.approved {
				t.Fatalf("approved = %t, want %t (%+v)", got.approved(), tc.approved, got)
			}
			if !tc.approved && got.Cause != denyByAutoRule {
				t.Errorf("refused as %q", got.Cause)
			}
		})
	}
}
