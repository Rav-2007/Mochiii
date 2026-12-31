package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mochiii/daemon/mcp"
	"mochiii/protocol"
)

// EVERY SERVER IS ONE MOCHIII CAN SEE AND STOP (owner's plan, 2026-12-30).
//
// Asked to run a site, the owner's agent ran `python3 -m http.server 8000 >
// /tmp/x.log 2>&1 & echo started`: a server nobody could list or stop, still
// up after Mochiii had gone, and open to the whole network. run_command's
// keep_running (bgprocess.go) does all of that right, and its description said
// to use it; saying so was not enough.
//
// A LINE THAT STARTS A SERVER ANY OTHER WAY IS NOT RUN, and the person is not
// asked about it: the model is handed the same call written with keep_running
// (runCommandPlacement, runplace.go). In the foreground such a line would hold
// the turn until its time limit and then be killed.
//
// ONLY WHAT IS PLAINLY A SERVER. A line is left alone when it ends the server
// itself (kill, timeout): that is a test of one, and nothing is left behind.

// serverSubcommands are programs that serve when given one of these first
// arguments; "" is the program given none that is not a flag.
var serverSubcommands = map[string]map[string]bool{
	"vite": {"": true, "dev": true, "serve": true, "preview": true}, "next": {"dev": true, "start": true},
	"nuxt": {"dev": true, "start": true}, "astro": {"dev": true, "preview": true}, "ng": {"serve": true},
	"react-scripts": {"start": true}, "webpack": {"serve": true}, "vue-cli-service": {"serve": true},
	"flask": {"run": true}, "rails": {"s": true, "server": true}, "hugo": {"server": true, "serve": true},
	"jekyll": {"serve": true, "s": true}, "mkdocs": {"serve": true}, "wrangler": {"dev": true},
	"streamlit": {"run": true}, "fastapi": {"dev": true, "run": true},
}

// serverPrograms serve whatever they are given.
var serverPrograms = map[string]bool{"uvicorn": true, "gunicorn": true, "hypercorn": true, "http-server": true,
	"live-server": true, "serve": true, "nodemon": true, "json-server": true, "browser-sync": true,
	"webpack-dev-server": true, "http.server": true}

var (
	packageRunners = map[string]bool{"npm": true, "pnpm": true, "yarn": true, "bun": true}
	packageExecs   = map[string]bool{"npx": true, "bunx": true, "pnpx": true}
	serverScripts  = map[string]bool{"start": true, "dev": true, "serve": true, "preview": true}
)

// isServerCommand reports a command (its words, without redirections, variables
// and wrappers) that starts a server and goes on until it is stopped.
func isServerCommand(words []string) bool {
	if len(words) == 0 {
		return false
	}
	program, args := strings.TrimSuffix(filepath.Base(words[0]), ".exe"), words[1:]
	for _, a := range args {
		if a == "--help" || a == "-h" || a == "--version" || len(args) == 1 && (a == "-v" || a == "-V") {
			return false
		}
	}
	first := func() string {
		for _, a := range args {
			if !strings.HasPrefix(a, "-") {
				return a
			}
		}
		return ""
	}
	switch {
	case strings.HasPrefix(program, "python") || program == "py":
		if len(args) >= 2 && args[0] == "-m" {
			return isServerCommand(args[1:])
		}
		return len(args) >= 2 && filepath.Base(args[0]) == "manage.py" && args[1] == "runserver"
	case packageExecs[program]:
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			args = args[1:]
		}
		return isServerCommand(args)
	case packageRunners[program]:
		script := first()
		if script == "run" || script == "exec" {
			_, args, _ = cutWords(args, script)
			if script == "exec" {
				return isServerCommand(args)
			}
			script = first()
		}
		return serverScripts[strings.SplitN(script, ":", 2)[0]]
	case program == "php":
		for _, a := range args {
			if a == "-S" {
				return true
			}
		}
		return first() == "artisan" && strings.Contains(strings.Join(args, " "), "artisan serve")
	case serverPrograms[program]:
		return true
	}
	subcommands := serverSubcommands[program]
	if subcommands[""] && len(args) > 0 && strings.HasPrefix(args[0], "-") {
		_, _, builds := cutWords(args, "build") // `vite --port 5173`: a flag's value is no subcommand
		return !builds
	}
	return subcommands[first()]
}

// cutWords cuts words around the first one that is sep.
func cutWords(words []string, sep string) (before, after []string, found bool) {
	for i, w := range words {
		if w == sep {
			return words[:i], words[i+1:], true
		}
	}
	return words, nil, false
}

// serverEnders are the programs that mean a line stops what it started.
var serverEnders = map[string]bool{"kill": true, "pkill": true, "killall": true, "taskkill": true, "fuser": true}

// serverInLine is the server command of a line that leaves one running, or
// waits on one, as it would be given to keep_running: "" when there is none.
// dir is the folder the line went to first. An ender BEFORE the server clears
// its port, and the server still stays; one after it, a trap or a timeout ends
// the server with the line.
func serverInLine(line string) (command, dir string) {
	background := startsInBackground(line)
	for _, words := range shellCommandWords(line) {
		if program := filepath.Base(words[0]); program == "trap" || command != "" && serverEnders[program] {
			return "", ""
		}
		if command != "" {
			continue
		}
		if len(words) == 2 && words[0] == "cd" {
			if lineDirIsAbs(words[1]) {
				dir = ""
			}
			dir = path.Join(dir, words[1])
			continue
		}
		plain := withoutRedirections(words)
		core := commandCore(words)
		// Sent to the background with a port named, it is a server whatever it
		// is called: `node server.js --port 3000 &`.
		named := background && len(core) > 0 && portInCommand(strings.Join(plain, " ")) > 0 && !isClient(core[0])
		if !isServerCommand(core) && !named {
			continue
		}
		for _, w := range plain[:len(plain)-len(core)] {
			if b := filepath.Base(w); b == "timeout" || b == "gtimeout" {
				return "", ""
			}
		}
		command = quotedLine(withoutStarters(plain))
	}
	return command, dir
}

// isClient reports a program that names a port to ask it something.
func isClient(program string) bool {
	switch filepath.Base(program) {
	case "curl", "wget", "nc", "ssh", "scp", "rsync", "psql", "mysql", "redis-cli", "lsof", "ss", "netstat", "xdg-open", "open", "echo", "docker":
		return true
	}
	return false
}

// withoutStarters is words without nohup and its like, after any NAME=VALUE.
func withoutStarters(words []string) []string {
	n := 0
	for n < len(words) && looksLikeEnvAssignment(words[n]) {
		n++
	}
	out := append([]string(nil), words[:n]...)
	for n < len(words) && backgroundStarters[filepath.Base(words[n])] {
		n++
	}
	return append(out, words[n:]...)
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:=@%+,~-]+$`)

// quotedLine is words as a shell line again. Double quotes, so that a $NAME in
// one still means what it did.
func quotedLine(words []string) string {
	out := make([]string, len(words))
	leading := true
	for i, w := range words {
		name := ""
		if leading = leading && looksLikeEnvAssignment(w); leading {
			name, w, _ = strings.Cut(w, "=")
			name += "="
		}
		if !plainWord.MatchString(w) && (w != "" || name == "") {
			w = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`").Replace(w) + `"`
		}
		out[i] = name + w
	}
	return strings.Join(out, " ")
}

// lineDirIsAbs reports whether a folder a line cds into is absolute. The line is
// shell, whose folders are slashed: "/srv/site" is absolute on Windows too, where
// filepath.IsAbs wants a drive letter, and joining them with filepath would turn
// "web/app" into "web\app".
func lineDirIsAbs(dir string) bool { return path.IsAbs(dir) || filepath.IsAbs(dir) }

// serverLineRefusal is why a call that starts a server some other way than
// keep_running is not run, and the call to make instead; "" for every other.
func serverLineRefusal(args runCommandArgs) string {
	if args.KeepRunning {
		return ""
	}
	command, dir := serverInLine(args.Command)
	if command == "" {
		return ""
	}
	instead := map[string]any{"command": command, "keep_running": true}
	if port := portInCommand(command); port > 0 {
		instead["port"] = port
	}
	switch {
	case lineDirIsAbs(dir): // a cwd is inside the project; elsewhere the line says where
		instead["command"] = "cd " + quotedLine([]string{dir}) + " && " + command
	case dir != "" || args.Cwd != "":
		instead["cwd"] = filepath.ToSlash(filepath.Join(args.Cwd, dir))
	}
	call, _ := json.Marshal(instead)
	return "it starts a server that Mochiii could not show the user, or stop. The user was not asked. " +
		"Start it with keep_running, which returns once it is serving, with its address. Call run_command with:\n" + string(call) +
		"\nAnything else the line did goes in a call of its own, after it."
}

// ---------------------------------------------------------------------------
// Who can reach it.
// ---------------------------------------------------------------------------

var pythonServer = regexp.MustCompile(`(-m\s+http\.server(?:\s+\d+\b)?)`) // the port stays next to the name, where portInCommand reads it

// keptPrivate is line with python's http.server, which listens on every
// network this computer is on unless told otherwise, told to listen on this
// computer alone. A line that says where to listen is left as it is.
func keptPrivate(line string) (string, bool) {
	if !pythonServer.MatchString(line) || strings.Contains(line, "--bind") || regexp.MustCompile(`\s-b[\s=]`).MatchString(line) {
		return line, false
	}
	return pythonServer.ReplaceAllString(line, "$1 --bind 127.0.0.1"), true
}

const keptPrivateNote = "It was started with --bind 127.0.0.1, so only this computer can open it. If the user wants to open it " +
	"from another device, such as a phone, start it with --bind 0.0.0.0. "

const openToNetworkNote = "Other devices on the user's network can open it too: say so if that matters for what it shows.\n"

// answersOnNetwork reports whether port answers on one of this computer's
// network addresses, and so to other devices as well.
func answersOnNetwork(port int) bool {
	addresses, err := net.InterfaceAddrs()
	if err != nil || port <= 0 {
		return false
	}
	tried := 0
	for _, a := range addresses {
		ip, ok := a.(*net.IPNet)
		if !ok || !ip.IP.IsGlobalUnicast() || ip.IP.To4() == nil {
			continue
		}
		if tried++; tried > 8 { // a machine with many container networks
			return false
		}
		if c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.IP.String(), strconv.Itoa(port)), bgDialTimeout); err == nil {
			_ = c.Close()
			return true
		}
	}
	return false
}

// openToNetwork is answersOnNetwork for the port p answers on.
func (p *bgProcess) openToNetwork() bool {
	port := p.port
	if _, printed := addressIn(p.address()); printed > 0 {
		port = printed
	}
	return p.running() && answersOnNetwork(port)
}

// ---------------------------------------------------------------------------
// Restarting, for the model.
// ---------------------------------------------------------------------------

func restartLaunchKey(p *bgProcess) string { return "restart:" + p.id + "\x00" + p.command }

// restartNamed is the process a background call would restart, nil for a call
// that restarts nothing.
func (s *Server) restartNamed(raw json.RawMessage) *bgProcess {
	var args struct {
		ID      string `json:"id"`
		Stop    bool   `json:"stop"`
		Restart bool   `json:"restart"`
	}
	if json.Unmarshal(raw, &args) != nil || !args.Restart || args.Stop {
		return nil
	}
	return s.background.procNamed(strings.TrimSpace(args.ID))
}

// backgroundLaunch is the background tool's launch probe. A restart starts the
// command again, on files that may have changed since the user agreed to it, so
// it is asked about like any launch; a listing and a stop start nothing.
func (s *Server) backgroundLaunch(raw json.RawMessage) mcp.LaunchPlan {
	p := s.restartNamed(raw)
	if p == nil {
		return mcp.LaunchPlan{Program: "the servers you agreed to"} // how the question names what is already running
	}
	return mcp.LaunchPlan{Needed: true, Program: "`" + truncateForClient(p.command, 80) + "`", Key: restartLaunchKey(p)}
}

// launchedLine is the command that a question about one of our own tools would
// start, for auto-approve to judge as it judges any command (autorule.go); ""
// for a call that starts none.
func (s *Server) launchedLine(req protocol.ToolApprovalRequest) (line, cwd string) {
	if req.Tool == "web_fetch" && req.LaunchesSubprocess { // a page check on the turn's edits (pagecheck.go)
		if _, p := s.ownServerCall(json.RawMessage(req.Arguments)); p != nil && !servesPlainFiles(p) {
			return p.command, s.folderOf(p)
		}
	}
	if req.Tool != bgToolName {
		return "", ""
	}
	if p := s.restartNamed(json.RawMessage(req.Arguments)); p != nil {
		return p.command, s.folderOf(p)
	}
	return "", ""
}

// folderOf is p's folder as the project names it.
func (s *Server) folderOf(p *bgProcess) string {
	root, err := s.realWorkspaceRoot()
	if err != nil {
		root = s.workspace
	}
	rel, err := filepath.Rel(realFolder(root), realFolder(p.dir))
	if err != nil {
		return ""
	}
	return rel
}

// restartTool is the background tool's restart.
func (s *Server) restartTool(ctx context.Context, id string) (mcp.Result, error) {
	p := s.background.procNamed(id)
	if p == nil {
		return toolError("no background process is called %q (background without id lists them)", id)
	}
	if !launchApproved(ctx, restartLaunchKey(p)) {
		return toolError("%s was not restarted: starting it again was not approved", p.id)
	}
	again, ready, err := s.restartBackground(ctx, p) // devservers.go
	if err != nil {
		return toolError("%s was not restarted: %v", p.id, err)
	}
	return mcp.Result{Content: fmt.Sprintf("Restarted %s at %s.\n", p.id, time.Now().Format("15:04:05")) + startedReport(again, ready)}, nil
}
