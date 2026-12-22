package main

import (
	"encoding/json"
	"path/filepath"

	"mochiii/daemon/mcp"
)

// A COMMAND THAT LEAVES SOMETHING RUNNING RUNS IN THE REAL PROJECT (owner,
// 2026-12-22: "yes, run background commands in the real project").
//
// Inside the project, run_command runs in the turn's working copy (runplace.go).
// The owner asked for a login page and then "Run the live server": the agent
// ran `cd .../trpio && nohup python3 -m http.server 8080 &`, the server started
// in the copy, the turn ended, the copy was removed -- and the server, still
// running, answered every page with 404 from a folder that no longer existed.
// A process that outlives the call outlives the turn, and so the copy; it is
// started in the real project instead, where its folder stays.
//
// WHAT THAT COSTS: such a command can change the real project while the turn
// runs. It is said so on the approval card (the same probe places it), what it
// changed is found and kept for /undo as for any command that runs there
// (runInProject), and the model is told the real project does not have its
// edits until they are applied. git that writes, installers and mixed lines keep
// their own rules: this decides only for a line that would otherwise run in the
// copy.

// backgroundStarters start the command after them so it outlives the shell.
var backgroundStarters = map[string]bool{"nohup": true, "setsid": true, "disown": true}

// startsInBackground reports whether a shell line leaves a process running
// after it returns: an unquoted `&` that ends a command (not `&&`, not a
// redirection's `2>&1` or `&>`), or a command started by nohup, setsid or
// disown.
func startsInBackground(line string) bool {
	for _, words := range shellCommandWords(line) {
		words = withoutRedirections(words)
		for len(words) > 0 && looksLikeEnvAssignment(words[0]) {
			words = words[1:]
		}
		if len(words) > 0 && backgroundStarters[filepath.Base(words[0])] {
			return true
		}
	}
	var quote rune
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else if r == '\\' && quote == '"' {
				i++
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '\\':
			i++
		case r == '&':
			if i+1 < len(rs) && (rs[i+1] == '&' || rs[i+1] == '>') {
				i++ // && or &>
				continue
			}
			if i > 0 && (rs[i-1] == '>' || rs[i-1] == '<') {
				continue // 2>&1, <&3
			}
			return true
		}
	}
	return false
}

// backgroundNote follows the result of a line run in the real project because
// it starts something in the background.
const backgroundNote = "\n[Mochiii: this line starts something that keeps running, so it ran in the user's real " +
	"project rather than in this turn's working copy, which is removed when the turn ends. A server started here " +
	"serves the real files: your edits reach them when they are applied, at the end of the turn.]"

// backgroundLine is whether a line runs in the real project because it starts
// something in the background: it would otherwise run in the working copy.
func backgroundLine(line string) bool {
	return classifyLine(line) == lineAnywhere && startsInBackground(line)
}

// withBackgroundNote adds backgroundNote to the result of a call that ran in the
// real project only because it starts something in the background.
func withBackgroundNote(res mcp.Result, raw json.RawMessage, proposals *proposalSink) mcp.Result {
	var args runCommandArgs
	if json.Unmarshal(raw, &args) != nil || proposals == nil || proposals.stageFrom == "" || res.IsError ||
		!backgroundLine(args.Command) {
		return res
	}
	res.Content += backgroundNote
	return res
}
