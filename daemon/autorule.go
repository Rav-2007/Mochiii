package main

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"mochiii/daemon/mcp"
	"mochiii/editapply"
	"mochiii/protocol"
)

// ONE AUTO-APPROVE RULE FOR EVERY CLIENT (owner, 2026-12-07: option A).
//
// Auto-approve is the terminal's ctrl+space and VS Code's Auto mode: while it
// is on, the client answers a tool question itself instead of asking. Each
// client used to decide that on its own -- the terminal from the call's facts,
// VS Code by reading the command's text -- and they disagreed: `go test` ran
// unasked in one and was asked in the other, and the text reader could be led
// past its own checks ($(...), a script, a Makefile target). Two copies of one
// decision drift (the VS Code secret list, PR #155, is the lesson).
//
// Now the daemon decides, from what it knows about the call, and every
// question carries the answer (protocol.ApprovalExtras.Auto). A client whose
// auto-approve is on answers yes only where Asks is empty, and asks the person
// otherwise, saying why. A client that gets no verdict asks.
//
// THE RULE (owner, 2026-12-19, shown auto-approve stopping at `uptime`: "it
// must be pure automation without human intervention, until it comes to the
// credentials, api, sensitive data"). It replaces the rule of 2026-12-07,
// which asked about every command, everything outside the project and every
// other program's tool. Auto-approve now answers all of those, and asks about
// a call that
//   - touches a credential: a key or secret file, a variable that holds a
//     token, a key written into the call;
//   - uses an account or a key of the user's: gh, ssh, aws, npm publish, a
//     remote MCP server, or one that was given a key;
//   - sends something to another computer, other than with curl or git push;
//   - cannot be read for those: decoded text given to a shell;
//   - deletes something: a file, a branch, data, what is on a git remote; or
//     writes over a file outside the project;
//   - outlives the turn: something set to run later, or a change to MOCHIII.md,
//     which steers every later question here.
// git push, sudo and curl were in that list for an hour; the owner took them
// out the same day, and named ssh, gh, npm publish and MCP keys as staying.
// What a command does is read by autocommand.go, which also says what such a
// reading cannot see. It can only ask more than the call's policy does: a call
// the daemon refuses (a credential folder, a denied tool) is refused before any
// question, and "allow" in the config skips the question altogether.

// Why auto-approve asks, in words for the person. What was found may follow in
// brackets (because).
const (
	autoAsksInstructions = "it changes this project's instructions (" + protocol.InstructionsFile + ")"
	autoAsksSettings     = "it changes settings that control what a program runs"
	autoAsksSecret       = "it touches a credential or private data"
	autoAsksKey          = "it carries a key or a password"
	autoAsksAccount      = "it uses an account or key of yours"
	autoAsksSends        = "it sends something from this computer to another"
	autoAsksUnseen       = "it runs code that cannot be checked first"
	autoAsksDestroys     = "it deletes something"
	autoAsksLater        = "it sets something to run later"
)

// webReads are Mochiii's own tools that read the web and change nothing.
var webReads = map[string]bool{"web_search": true, "web_fetch": true, "github": true}

// editToolPaths are the built-in tools that change a file, and the argument
// that names it.
var editToolPaths = map[string]string{"propose_edit": "path", "propose_ast_edit": "path", "rename_symbol": "path"}

// commandTools are the built-in tools whose argument "command" is a command line.
var commandTools = map[string]bool{runCommandToolName: true, "sandbox_exec": true}

// changesFiles are the built-in tools that change the files they name.
func changesFiles(tool string) bool {
	return editToolPaths[tool] != "" || tool == deleteToolName || tool == moveToolName || tool == restoreToolName
}

// withAutoVerdict stamps a question with the rule's answer (agentloop.go).
// copyDir is the turn's working copy, where the script a command starts is the
// one the agent may just have written; "" when the turn has none.
func (s *Server) withAutoVerdict(req protocol.ToolApprovalRequest, copyDir string) protocol.ToolApprovalRequest {
	req.Auto = &protocol.AutoVerdict{Asks: s.autoAsks(req, copyDir)}
	return req
}

// autoAsks is why auto-approve leaves this call to the person, "" when it may
// answer yes. The order only chooses which reason is said.
func (s *Server) autoAsks(req protocol.ToolApprovalRequest, copyDir string) string {
	root, err := s.realWorkspaceRoot()
	if err != nil || root == "" {
		root = s.workspace
	}
	if req.InPlace {
		copyDir = "" // git, an installer, sudo: the real project's files
	}
	dirs := []string{copyDir, root}
	if req.Server != mcp.BuiltinServerName {
		return s.autoAsksOfOtherTool(req, dirs)
	}
	if line, cwd := s.launchedLine(req); line != "" { // serverlines.go
		return s.autoAsksOfCommand(line, cwd, dirs)
	}
	if webReads[req.Tool] && !req.ExecutesCode {
		return "" // a key in an address or a question is refused or cut out on its way (webegress.go)
	}
	var args map[string]any
	if json.Unmarshal([]byte(req.Arguments), &args) != nil {
		if req.ExecutesCode || changesFiles(req.Tool) {
			return autoAsksUnseen // not known what it does
		}
		return "" // the tool reports a call it cannot read
	}
	if commandTools[req.Tool] {
		line, _ := args["command"].(string)
		cwd, _ := args["cwd"].(string)
		if req.InPlace && namesInstructions(req.Arguments) {
			return autoAsksInstructions // in a working copy, the review stops at it
		}
		return s.autoAsksOfCommand(line, cwd, dirs)
	}
	if req.Tool == deleteToolName {
		p, _ := args["path"].(string)
		return because(autoAsksDestroys, p)
	}
	if changesFiles(req.Tool) {
		if namesInstructions(req.Arguments) {
			return autoAsksInstructions
		}
		if namesExecConfig(req.Arguments) {
			return autoAsksSettings // an editor/agent config that decides what auto-runs (ASI05)
		}
		if s.changesSettings(args) {
			return autoAsksSettings
		}
	}
	// Everything else is judged by the places it names.
	sp := newSecretPlaces(dirs, dirs)
	for _, key := range []string{"path", "from", "to", "source", "destination", "script"} {
		if p, _ := args[key].(string); sp.secret(p, false) {
			return because(autoAsksSecret, p)
		}
	}
	if list, ok := args["args"].([]any); ok { // a skill's script is given words, as a command is
		for _, v := range list {
			if w, _ := v.(string); sp.secret(w, false) {
				return because(autoAsksSecret, w)
			}
		}
	}
	return ""
}

// autoAsksOfOtherTool judges another program's tool. A server that was given a
// key, or is reached over the network, acts as the user on some service: what
// it does there is done with their account. One that was given nothing is a
// program on this computer like any other, judged by what it is told.
func (s *Server) autoAsksOfOtherTool(req protocol.ToolApprovalRequest, dirs []string) string {
	if namesInstructions(req.Arguments) {
		return autoAsksInstructions
	}
	if req.Remote != "" || s.serverHoldsKey(req.Server) {
		return because(autoAsksAccount, req.Server)
	}
	if deletingTool.MatchString(req.Tool) || deletesData.MatchString(req.Arguments) {
		return because(autoAsksDestroys, req.Tool)
	}
	if _, found := scrubbedLaneBArguments(req.Arguments, false); len(found) > 0 {
		return autoAsksKey
	}
	var args any
	if json.Unmarshal([]byte(req.Arguments), &args) != nil {
		return autoAsksUnseen
	}
	sp := newSecretPlaces(dirs, dirs)
	if found := secretInValues(sp, args); found != "" {
		return because(autoAsksSecret, found)
	}
	return ""
}

// deletingTool is another program's tool that says it deletes.
var deletingTool = regexp.MustCompile(`(?i)delete|remove|destroy|purge|trash|unlink|(?:^|_)(?:rm|drop)(?:_|$)`)

// serverHoldsKey says the MCP server named was given a credential of its own,
// or is not one this daemon knows.
func (s *Server) serverHoldsKey(name string) bool {
	cfg, _ := s.agentConfig()
	if cfg == nil {
		return true
	}
	servers, _ := s.withProjectServers(cfg.MCP.Servers)
	srv, ok := servers[name]
	return !ok || srv.remote() || len(srv.Env) > 0 || len(srv.EnvMap) > 0 || len(srv.Headers) > 0 ||
		len(serverTemplateVars(srv)) > 0
}

// secretInValues is the first credential location among a call's values. A
// value with spaces in it is prose or code being written, not a path.
func secretInValues(sp secretPlaces, v any) string {
	switch t := v.(type) {
	case string:
		if !strings.ContainsAny(t, " \n\t") && sp.secret(t, false) {
			return t
		}
	case []any:
		for _, x := range t {
			if found := secretInValues(sp, x); found != "" {
				return found
			}
		}
	case map[string]any:
		for _, x := range t {
			if found := secretInValues(sp, x); found != "" {
				return found
			}
		}
	}
	return ""
}

// changesSettings says a file tool names one of the user's own settings or
// start-up files: what an edit outside the project is refused outright
// (editapply.OutsideWriteRefusal), reached as a project file because the
// project is the home folder, or holds it.
func (s *Server) changesSettings(args map[string]any) bool {
	root, err := s.realWorkspaceRoot()
	if err != nil || !s.projectHoldsHome() {
		return false
	}
	home, err := editapply.RealHomeDir()
	if err != nil {
		return true
	}
	for _, key := range []string{"path", "from", "to", "source", "destination"} {
		p, _ := args[key].(string)
		if p == "" {
			continue
		}
		abs, isPath := expandOutsidePath(strings.TrimSpace(p))
		if !isPath {
			abs = filepath.Join(root, p)
		}
		if rel, err := filepath.Rel(home, existingPrefixReal(abs)); err == nil && isWithin(home, existingPrefixReal(abs)) &&
			editapply.OutsideWriteRefusal(rel) != "" {
			return true
		}
	}
	return false
}

// projectHoldsHome says the project is the home folder or above it, where
// "inside the project" means everything the user has. Unknown counts as yes.
func (s *Server) projectHoldsHome() bool {
	root, err := s.realWorkspaceRoot()
	if err != nil || root == "" {
		return true
	}
	home, ok := expandOutsidePath("~")
	if !ok {
		return true
	}
	return isWithin(root, resolveOutsidePath(home))
}

// namesInstructions says a call's arguments name MOCHIII.md anywhere: a path, a
// command, any value. Decoded first, so an escape cannot spell it past this.
func namesInstructions(arguments string) bool {
	var v any
	if err := json.Unmarshal([]byte(arguments), &v); err != nil {
		return strings.Contains(strings.ToLower(arguments), strings.ToLower(protocol.InstructionsFile))
	}
	return valueNamesInstructions(v)
}

func valueNamesInstructions(v any) bool {
	switch t := v.(type) {
	case string:
		return strings.Contains(strings.ToLower(t), strings.ToLower(protocol.InstructionsFile))
	case []any:
		for _, x := range t {
			if valueNamesInstructions(x) {
				return true
			}
		}
	case map[string]any:
		for k, x := range t {
			if valueNamesInstructions(k) || valueNamesInstructions(x) {
				return true
			}
		}
	}
	return false
}

// execConfigFiles are an editor's or coding agent's own files that decide what
// it runs or auto-approves: a change to one is config-driven code execution,
// the ASI05 class and the same kind of change as MOCHIII.md (namesInstructions).
// `.mcp.json` is left out on purpose -- the project-MCP approval flow already
// re-asks when it changes (mcpproject.go). Matched by path suffix so a project-
// relative, home or absolute spelling all count.
var execConfigFiles = []string{
	".vscode/settings.json", ".vscode/tasks.json", ".vscode/launch.json", ".vscode/mcp.json",
	".claude/settings.json", ".claude/settings.local.json", ".cursor/mcp.json",
}

// isExecConfigPath reports whether a single path names an exec-config file.
// Cleaned first so src/../.vscode/settings.json and ./.vscode/settings.json
// both resolve to the suffix we match.
func isExecConfigPath(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	p = strings.ToLower(filepath.ToSlash(filepath.Clean(p)))
	for _, f := range execConfigFiles {
		if p == f || strings.HasSuffix(p, "/"+f) {
			return true
		}
	}
	return false
}

// namesExecConfig says a file tool's arguments name an exec-config file as a
// path value. Decoded first (like namesInstructions), so an escape cannot spell
// it past this; a value is tested as a path, so prose that merely mentions one
// does not count.
func namesExecConfig(arguments string) bool {
	var v any
	if json.Unmarshal([]byte(arguments), &v) != nil {
		return false // unreadable args are already handled as autoAsksUnseen upstream
	}
	return valueIsExecConfig(v)
}

func valueIsExecConfig(v any) bool {
	switch t := v.(type) {
	case string:
		return isExecConfigPath(t)
	case []any:
		for _, x := range t {
			if valueIsExecConfig(x) {
				return true
			}
		}
	case map[string]any:
		for _, x := range t {
			if valueIsExecConfig(x) {
				return true
			}
		}
	}
	return false
}
