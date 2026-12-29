package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// READING A COMMAND FOR AUTO-APPROVE (owner, 2026-12-19: auto "must be pure
// automation without human intervention, until it comes to the credentials,
// api, sensitive data").
//
// Auto-approve runs a command unasked unless reading it finds one of these:
//
//   - it names a credential: a key or secret file, a credential folder, a
//     variable that holds a token, or a key written into the command itself;
//   - it acts with an account the user is signed in to: gh, ssh, aws,
//     npm publish;
//   - it sends something to another computer, other than with curl, wget or
//     git push;
//   - it runs code written so that it cannot be read: decoded text;
//   - it deletes something: a file, a branch, a tag, a container's data, a
//     table, a system package, what is on a git remote (owner, the same day:
//     "ask if the branch or deleting something"). Not a temporary file, or one
//     only this turn made; nor does it ask about build output a project's
//     .gitignore names, which a working copy does not hold;
//   - it writes over a file outside the project, or wipes a disk;
//   - it sets something to run later: crontab, a shell's start-up file.
//
// git push, sudo and curl run (owner, the same day, shown the first version of
// this list: the pushes, sudo and curl are to be automatic; ssh, gh, npm
// publish and MCP keys are not). `curl ... | sh` and an upload are curl's, so
// they run too; a credential in any of the three is still a credential. What
// sudo runs is judged as if it were run without it.
//
// It reads the whole line: every command in it, the ones inside $(...),
// `sh -c`, xargs and find -exec, the script a line starts, the npm script or
// make target it names, and NAME=value set earlier in it.
//
// WHAT THIS IS NOT. It is a reading of the text, not a wall. A command written
// to hide what it opens (a path assembled at run time inside a compiled
// program, a script that fetches another) can pass it, as it could pass a
// person pressing y. docs/RESIDUAL_RISKS.md has it; the layers that do not
// depend on it are the working copy (which leaves .gitignored files such as
// .env out), the daemon's own keys being absent from the command's environment
// (runCommandEnv), and known keys being cut from what the model is shown.

const (
	maxScriptBytes   = 512 << 10 // past it a script is not a person's
	maxCommandNested = 6         // $(...), sh -c and scripts inside each other
)

// commandReader reads one command line.
type commandReader struct {
	sp       secretPlaces
	dirs     []string // where it runs: the working copy, if there is one, and the project
	vars     map[string]string
	depth    int
	decodes  bool            // something on the line turns text into other text
	feeds    bool            // its names are handed on: xargs, find -exec, while read
	inFile   bool            // the line is a script file's, not the model's own
	printed  string          // what echo and printf on the line print: a shell may be reading it
	assigned map[string]bool // variables the line gives a value of its own
	subs     []string        // the commands inside $(...), each standing in the line as $__subN
	defined  map[string]bool // functions a script defines: its own `pass` is not the password store
}

// autoAsksOfCommand is why auto-approve leaves this command to the person, ""
// when it may run. dirs are where it runs: the working copy, if any, then the
// project; cwd is the folder in them it starts in.
func (s *Server) autoAsksOfCommand(line, cwd string, dirs []string) string {
	line = neutralizeInvisible(line)
	if _, found := scrub(line, false); len(found) > 0 {
		return autoAsksKey
	}
	if hit, _ := s.currentCredScrubber().scan(line); hit {
		return autoAsksKey
	}
	if _, found := redactNamedAssignments(line); len(found) > 0 || hasURLPassword(line) {
		return autoAsksKey
	}
	var at, set []string
	for _, d := range dirs {
		if d == "" {
			continue
		}
		set = append(set, d)
		if cwd != "" && !filepath.IsAbs(cwd) {
			at = append(at, filepath.Join(d, cwd))
		}
		at = append(at, d)
	}
	r := &commandReader{sp: newSecretPlaces(at, dirs), dirs: set, vars: map[string]string{},
		defined: map[string]bool{}, assigned: map[string]bool{}}
	return r.line(line)
}

func (r *commandReader) line(line string) string {
	if r.depth++; r.depth > maxCommandNested {
		return autoAsksUnseen
	}
	defer func() { r.depth-- }()
	r.feeds = r.feeds || feedsNames.MatchString(line)
	if !r.inFile && hiddenText.MatchString(line) {
		return autoAsksUnseen
	}
	// cmd.exe reads `\` as part of a path, which the splitting below takes as
	// an escape; the line is read as text as well there.
	if runtime.GOOS == "windows" {
		if found := r.sp.secretInText(line); found != "" {
			return because(autoAsksSecret, found)
		}
	}
	// A here-document is what a command is given, not a command of its own;
	// one whose end is not quoted still runs the $(...) in it.
	bare, bodies := withoutHeredocs(line)
	for _, m := range assignment.FindAllStringSubmatch(bare, -1) {
		if v := strings.TrimLeft(m[2], "\"${"); !strings.HasPrefix(v, m[1]) { // X=$X says nothing new of X
			r.assigned[m[1]] = true
		}
	}
	bare, inner := r.liftSubstitutions(bare)
	_, inBodies := r.liftSubstitutions(bodies)
	for _, in := range append(inner, inBodies...) {
		if why := r.line(in); why != "" {
			return why
		}
	}
	for _, m := range shellFunction.FindAllStringSubmatch(bare, -1) {
		if !alwaysAnAccount[m[1]] {
			r.defined[m[1]] = true
		}
	}
	for _, words := range shellCommandWords(bare) {
		if why := r.command(words, bodies); why != "" {
			return why
		}
	}
	return ""
}

var assignment = regexp.MustCompile(`(?m)(?:^|[\s;&|(])([A-Za-z_]\w*)=(\S*)`)

var shellFunction = regexp.MustCompile(`(?m)^\s*(?:function\s+)?([\w-]+)\s*\(\)`)

// alwaysAnAccount are programs a function of the same name only wraps.
var alwaysAnAccount = map[string]bool{"git": true, "gh": true, "ssh": true, "scp": true, "sudo": true, "doas": true, "npm": true,
	"aws": true, "gcloud": true, "kubectl": true, "gpg": true}

var heredocStart = regexp.MustCompile(`(?:^|[^<])<<-?[ \t]*\\?['"]?(\w+)['"]?`)

// withoutHeredocs is a line without its here-documents, and their text.
func withoutHeredocs(line string) (bare, bodies string) {
	if !strings.Contains(line, "<<") {
		return line, ""
	}
	var kept, taken []string
	var ends []string
	for _, l := range strings.Split(line, "\n") {
		if len(ends) > 0 {
			if strings.TrimLeft(l, "\t") == ends[0] {
				ends = ends[1:]
			} else {
				taken = append(taken, l)
			}
			continue
		}
		for _, m := range heredocStart.FindAllStringSubmatch(l, -1) {
			ends = append(ends, m[1])
		}
		kept = append(kept, heredocStart.ReplaceAllString(l, " "))
	}
	return strings.Join(kept, "\n"), strings.Join(taken, "\n")
}

var (
	feedsNames = regexp.MustCompile(`\bxargs\b|-exec(dir)?\b|\bread\b|\bparallel\b`)
	// hiddenText is a $'...' that spells characters by number.
	hiddenText = regexp.MustCompile(`\$'[^']*\\(x[0-9a-fA-F]|[0-7]{2}|u[0-9a-fA-F])`)
	shellVar   = regexp.MustCompile(`\$(\w+)|\$\{(\w+)\}`)
	shellWord  = map[string]bool{"then": true, "do": true, "else": true, "elif": true, "if": true, "while": true,
		"until": true, "!": true, "{": true, "}": true, "fi": true, "done": true, "time": true}
)

// because is a reason with what was found, made one short clean line: the text
// is the model's, and it is shown on a person's terminal.
func because(reason, found string) string {
	found = strings.Join(strings.FieldsFunc(neutralizeInvisible(found), func(c rune) bool { return c <= ' ' || c == 0x7f || (c >= 0x80 && c < 0xa0) }), " ")
	found = liftedSub.ReplaceAllString(found, "$$(...)")
	if found == "" {
		return reason
	}
	return reason + " (" + truncateForClient(found, 48) + ")"
}

// ranProgram is programName for a word of a command line, where Windows' npm is
// npm.cmd.
func ranProgram(word string) string {
	name := programName(word)
	return strings.TrimSuffix(strings.TrimSuffix(name, ".cmd"), ".bat")
}

// command judges one command of a line. body is the line's here-documents.
func (r *commandReader) command(words []string, body string) string {
	for len(words) > 0 && shellWord[words[0]] {
		words = words[1:]
	}
	raw := words
	words = make([]string, len(raw))
	for i, w := range raw {
		// A variable that holds a credential is named before it is filled in.
		if name := r.secretVar(w); name != "" {
			return because(autoAsksSecret, name)
		}
		words[i] = r.fill(w)
	}
	for _, target := range redirectTargets(words) {
		if r.sp.secret(target, false) {
			return because(autoAsksSecret, target)
		}
		if why := r.writes(target); why != "" {
			return why
		}
		if strings.HasPrefix(target, "/dev/tcp/") || strings.HasPrefix(target, "/dev/udp/") {
			return because(autoAsksSends, target)
		}
	}
	for _, target := range overwritten(words) {
		if r.sp.isFile(target) && r.cannotRestore(target) {
			return because(autoAsksDestroys, "writes over "+target)
		}
	}
	// NAME=value on its own, or in front: remembered for the words after it.
	for _, w := range words {
		if !looksLikeEnvAssignment(w) {
			break
		}
		name, value, _ := strings.Cut(w, "=")
		r.vars[name] = value
		if r.sp.secret(value, false) {
			return because(autoAsksSecret, value)
		}
	}
	core := commandCore(words)
	if len(core) == 0 {
		for _, w := range words { // `env` and nothing else prints every variable
			if ranProgram(w) == "env" {
				return because(autoAsksSecret, "the environment")
			}
		}
		return ""
	}
	program, args := ranProgram(core[0]), core[1:]
	if r.sp.secret(core[0], false) {
		return because(autoAsksSecret, core[0])
	}
	if program == "cd" || program == "pushd" {
		r.cd(args)
		return ""
	}
	if program == "sudo" || program == "doas" {
		return r.asRoot(args, body)
	}
	if why := r.wrapped(program, args); why != "" {
		return why
	}
	if why := r.arguments(program, args); why != "" {
		return why
	}
	if why := r.changesExecConfig(program, args, words); why != "" {
		return why
	}
	if !r.defined[program] && usesAccount(program, args) {
		return because(autoAsksAccount, accountSaid(program, args))
	}
	if why := r.sends(program, args); why != "" {
		return why
	}
	if why := r.destroys(program, args, body); why != "" {
		return why
	}
	if why := r.schedules(program, args); why != "" {
		return why
	}
	if program == "echo" || program == "printf" {
		r.printed += strings.Join(args, " ") + "\n"
	}
	r.decodes = r.decodes || decodesText(program, args)
	return r.runs(core[0], program, args, body)
}

// asRoot judges what sudo or doas runs, as if it ran without it. sudo -S is
// given the password in the line, or in what is piped to it.
func (r *commandReader) asRoot(args []string, body string) string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "--" {
		flag := args[0]
		args = args[1:]
		short := !strings.HasPrefix(flag, "--")
		if flag == "--stdin" || short && strings.Contains(flag, "S") {
			return autoAsksKey
		}
		if flag == "-e" || flag == "--edit" { // sudoedit: every argument is a file it writes
			return r.command(append([]string{"tee"}, args...), body)
		}
		if takes := short && strings.ContainsRune("ughpCDRTrt", rune(flag[len(flag)-1])) ||
			slices.Contains([]string{"--user", "--group", "--host", "--prompt", "--chdir"}, flag); takes && len(args) > 0 {
			args = args[1:]
		}
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return r.command(args, body)
}

// cd moves where the words after it are looked for. Somewhere that cannot be
// read from the line is nowhere, so what is deleted there is asked about.
func (r *commandReader) cd(args []string) {
	to := "~"
	if words := plainWords("cd", args); len(words) > 0 {
		to = words[0]
	}
	if to = r.sp.expandHome(to); strings.Contains(to, "$") {
		r.sp.dirs = nil
		return
	}
	r.sp.dirs = r.sp.candidates(to)
}

// fill puts in the variables this line set itself.
func (r *commandReader) fill(w string) string {
	if len(r.vars) == 0 || !strings.Contains(w, "$") {
		return w
	}
	return shellVar.ReplaceAllStringFunc(w, func(m string) string {
		if v, ok := r.vars[strings.Trim(m, "${}")]; ok {
			return v
		}
		return m
	})
}

// secretVar is the credential variable w reads, unless this line set it.
func (r *commandReader) secretVar(w string) string {
	for _, m := range shellEnv.FindAllStringSubmatch(w, -1) {
		name := m[1] + m[2]
		if !r.assigned[name] && secretEnvName(name) {
			return name
		}
	}
	return ""
}

// redirectTargets are the files a command's redirections name.
func redirectTargets(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		w := strings.TrimLeft(words[i], "0123456789&")
		if !strings.HasPrefix(w, ">") && !strings.HasPrefix(w, "<") {
			continue
		}
		w = strings.TrimLeft(w, "<>&|")
		if w == "" && i+1 < len(words) {
			i++
			w = words[i]
		}
		if w != "" && strings.Trim(w, "0123456789-") != "" {
			out = append(out, w)
		}
	}
	return out
}

// overwritten are the files a command's redirections empty first: `>x`, not
// `>>x`.
func overwritten(words []string) []string {
	var out []string
	for i, w := range words {
		w = strings.TrimLeft(w, "012&")
		if !strings.HasPrefix(w, ">") || strings.HasPrefix(w, ">>") || strings.HasPrefix(w, ">&") {
			continue
		}
		if w = strings.TrimLeft(w, ">|"); w == "" && i+1 < len(words) {
			w = words[i+1]
		}
		out = append(out, w)
	}
	return out
}

// liftSubstitutions takes the commands inside $(...), <(...) and backticks out
// of a line -- they run wherever they stand, and their quotes are their own --
// and leaves $__subN where each stood. Text in single quotes is left alone.
func (r *commandReader) liftSubstitutions(line string) (bare string, inner []string) {
	var b strings.Builder
	lift := func(in string) {
		fmt.Fprintf(&b, "$__sub%d", len(r.subs))
		r.subs = append(r.subs, in)
		inner = append(inner, in)
	}
	single, double := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case single:
			single = c != '\''
		case c == '\\' && i+1 < len(line):
			b.WriteByte(c)
			i++
			c = line[i]
		case c == '\'' && !double:
			single = true
		case c == '"':
			double = !double
		case c == '`':
			end := strings.IndexByte(line[i+1:], '`')
			if end < 0 {
				end = len(line) - i - 1
			}
			lift(line[i+1 : i+1+end])
			i += end + 1
			continue
		case (c == '$' || (c == '<' || c == '>') && !double) && i+1 < len(line) && line[i+1] == '(':
			end := closingParen(line, i+2)
			if in := line[i+2 : end]; strings.HasPrefix(in, "(") && strings.HasSuffix(in, ")") {
				sum, _ := r.liftSubstitutions(in[1 : len(in)-1]) // $((1+2)) runs only what it nests
				inner = append(inner, r.subsIn(sum)...)
				b.WriteByte('0')
			} else {
				lift(in)
			}
			i = end
			continue
		}
		b.WriteByte(c)
	}
	return b.String(), inner
}

// closingParen is the index of the parenthesis that closes one opened just
// before i, or the line's end, reading past quotes and nested ones.
func closingParen(line string, i int) int {
	depth, quote := 1, byte(0)
	for ; i < len(line); i++ {
		c := line[i]
		switch {
		case quote == '\'':
			if c == quote {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '$' && i+1 < len(line) && line[i+1] == '(':
			i = closingParen(line, i+2)
		case c == '"':
			quote ^= '"'
		case quote != 0:
		case c == '\'':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(line)
}

var liftedSub = regexp.MustCompile(`\$__sub(\d+)`)

// subsIn are the commands whose output stands in word.
func (r *commandReader) subsIn(word string) []string {
	var out []string
	for _, m := range liftedSub.FindAllStringSubmatch(word, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil && n < len(r.subs) {
			out = append(out, r.subs[n])
		}
	}
	return out
}

// shells read a command line; interpreters read a program.
var (
	shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "ash": true,
		"cmd": true, "powershell": true, "pwsh": true, "source": true, ".": true}
	interpreters = map[string]bool{"python": true, "python2": true, "python3": true, "py": true, "node": true,
		"nodejs": true, "deno": true, "bun": true, "ruby": true, "perl": true, "php": true, "lua": true, "osascript": true,
		"ts-node": true, "tsx": true, "rscript": true}
)

func isInterpreter(program string) bool {
	return interpreters[program] || strings.HasPrefix(program, "python3.") || strings.HasPrefix(program, "python2.")
}

func decodesText(program string, args []string) bool {
	has := func(want ...string) bool {
		for _, a := range args {
			for _, w := range want {
				if a == w {
					return true
				}
			}
		}
		return false
	}
	switch program {
	case "base64", "base32":
		return has("-d", "-D", "--decode", "-di")
	case "xxd":
		return has("-r", "-p", "-rp")
	case "openssl":
		return has("-d")
	case "rev", "uudecode", "gunzip", "zcat", "gpg":
		return true
	case "certutil":
		return has("-decode", "/decode")
	}
	return false
}

// wrapped judges the command another one runs.
func (r *commandReader) wrapped(program string, args []string) string {
	switch program {
	case "eval", "watch", "parallel":
		if r.decoded(strings.Join(args, " ")) {
			return autoAsksUnseen
		}
		return r.line(strings.Join(withoutFlags(args), " "))
	case "xargs":
		if rest := withoutFlags(args); len(rest) > 0 {
			switch core := commandCore(rest); {
			case len(core) == 0:
			case slices.Contains([]string{"rm", "unlink", "shred", "rmdir", "trash"}, ranProgram(core[0])):
				return because(autoAsksDestroys, "each file it is given") // the list is not in the line
			}
			return r.command(rest, "")
		}
	case "find", "fd":
		for i, a := range args {
			if strings.HasPrefix(a, "-exec") || a == "-ok" || a == "-okdir" || a == "-x" {
				if i+1 < len(args) {
					return r.command(args[i+1:], "")
				}
			}
		}
	}
	return ""
}

// withoutFlags drops the flags in front of the first plain word, with the
// values xargs' and watch's take.
func withoutFlags(args []string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		takesValue := len(args[0]) == 2 && strings.Contains("nILPsdEaj", args[0][1:])
		args = args[1:]
		if takesValue && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

// namesOnly are programs that print or check a name and do not read the file.
var namesOnly = map[string]bool{"echo": true, "printf": true, "test": true, "[": true, "[[": true, "ls": true,
	"stat": true, "basename": true, "dirname": true, "mkdir": true, "command": true, "which": true, "type": true,
	"read": true, "realpath": true, "du": true}

// patternFirst are programs whose first plain argument is a pattern, not a file.
var patternFirst = map[string]bool{"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true, "sed": true, "jq": true, "yq": true}

// wholeTree are programs that read everything under a folder they are given.
var wholeTree = map[string]bool{"tar": true, "zip": true, "7z": true, "7za": true, "cp": true, "rsync": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true, "rar": true}

// arguments judges the files and text a command is given.
func (r *commandReader) arguments(program string, args []string) string {
	switch program {
	case "printenv":
		if len(args) == 0 {
			return because(autoAsksSecret, "the environment")
		}
		for _, a := range args {
			if secretEnvName(a) {
				return because(autoAsksSecret, a)
			}
		}
	case "export", "declare", "typeset", "set":
		if len(args) == 0 || len(args) == 1 && program != "set" && (args[0] == "-p" || args[0] == "-x") {
			return because(autoAsksSecret, "the environment")
		}
		for _, a := range args {
			if name, value, ok := strings.Cut(a, "="); ok {
				r.vars[name] = value
			}
		}
	case "compgen":
		return because(autoAsksSecret, "the environment")
	case "ps": // BSD's e, as in `ps eww`, prints every program's environment
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") && strings.Contains(args[0], "e") {
			return because(autoAsksSecret, "the environment")
		}
	case "nmcli":
		if slices.Contains(args, "-s") || slices.Contains(args, "--show-secrets") || slices.Contains(args, "show-password") {
			return because(autoAsksSecret, "saved Wi-Fi passwords")
		}
	case "find", "fd":
		if r.feeds && len(args) > 0 && r.sp.holdsHome(args[0]) {
			return because(autoAsksSecret, "all of "+args[0])
		}
	case "docker", "podman": // -v /:/host gives the container the home folder
		for _, a := range args {
			if from, _, ok := strings.Cut(a, ":"); ok && strings.HasPrefix(from, "/") && r.sp.holdsHome(from) {
				return because(autoAsksSecret, "all of "+from)
			}
		}
	case "xclip", "xsel", "wl-paste", "pbpaste", "get-clipboard":
		return because(autoAsksSecret, "the clipboard")
	}
	code := isInterpreter(program) || shells[program] || program == "awk" || program == "gawk"
	names := namesOnly[program] && !r.feeds
	pattern := patternFirst[program]
	skip := false
	for i, a := range args {
		if skip {
			skip = false
			continue
		}
		if a == "--exclude" || a == "--exclude-dir" || a == "--ignore-file" {
			skip = true
			continue
		}
		if a == "" {
			pattern = false // an empty pattern: everything
			continue
		}
		if strings.HasPrefix(a, "--exclude") {
			continue
		}
		if strings.Contains(strings.ToLower(a), "_authtoken") {
			return because(autoAsksSecret, a)
		}
		if program == "git" && (a == "-m" || a == "--message" || a == "-am") {
			skip = true // a commit message is prose
			continue
		}
		if program == "git" && i == 0 {
			continue
		}
		if pattern && (a == "-e" || a == "--regexp") {
			pattern, skip = false, true
			continue
		}
		if pattern && !strings.HasPrefix(a, "-") {
			pattern = false
			continue
		}
		if names {
			continue
		}
		if wholeTree[program] && !strings.HasPrefix(a, "-") && r.sp.holdsHome(a) {
			return because(autoAsksSecret, "all of "+a)
		}
		if strings.ContainsAny(a, " \n\t;\"'(){}") && !r.sp.isFile(a) {
			if code {
				if why := r.program(a, ""); why != "" {
					return why
				}
			}
			if !strings.ContainsAny(a, "{}") || strings.ContainsAny(a, " \n\t") {
				continue
			}
		}
		for _, p := range pathsIn(a) {
			if r.sp.secret(p, false) {
				return because(autoAsksSecret, p)
			}
		}
	}
	return ""
}

// pathsIn are the paths one word may hold: itself, and what follows an `=`,
// `@`, `:` or `,` (--data=@x, -v a:b), and each way a {a,b} can be read.
func pathsIn(word string) []string {
	if strings.Contains(word, "://") {
		if rest, ok := strings.CutPrefix(word, "file://"); ok {
			return []string{rest}
		}
		return nil
	}
	if open, end := strings.IndexByte(word, '{'), strings.IndexByte(word, '}'); open >= 0 && end > open && !strings.Contains(word, "${") {
		var out []string
		for _, alt := range strings.Split(word[open+1:end], ",") {
			out = append(out, pathsIn(word[:open]+alt+word[end+1:])...)
		}
		return out
	}
	out := []string{word}
	if strings.ContainsAny(word, "=@:,") {
		out = append(out, strings.FieldsFunc(word, func(c rune) bool { return strings.ContainsRune("=@:,<", c) })...)
	}
	// -f.env: a flag and its value in one word.
	if len(word) > 2 && word[0] == '-' && word[1] != '-' {
		out = append(out, word[2:])
	}
	return out
}

// accountPrograms act with an account or a key the user is signed in with.
// nil is every use of them; otherwise the subcommands that do.
var accountPrograms = map[string][]string{
	"ssh": nil, "scp": nil, "sftp": nil, "ssh-add": nil, "ssh-copy-id": nil, "ssh-keygen": nil, "gpg": nil, "gpg2": nil,
	"pass": nil, "op": nil, "bw": nil, "vault": nil, "secret-tool": nil, "keyring": nil, "kwallet-query": nil,
	"security": nil, "cmdkey": nil, "aws": nil, "gcloud": nil, "gsutil": nil, "bq": nil, "az": nil, "kubectl": nil,
	"helm": nil, "doctl": nil, "heroku": nil, "vercel": nil, "netlify": nil, "flyctl": nil, "fly": nil, "railway": nil,
	"wrangler": nil, "firebase": nil, "supabase": nil, "stripe": nil, "gh": nil, "glab": nil, "hub": nil, "twine": nil,
	"terraform": nil, "tofu": nil, "pulumi": nil, "ansible": nil, "ansible-playbook": nil, "rclone": nil, "s3cmd": nil,
	"su": nil, "pkexec": nil, "passwd": nil, "runas": nil,
	"git":    {"credential", "send-email"},
	"npm":    {"publish", "login", "adduser", "token", "logout", "owner", "access", "deprecate", "unpublish", "dist-tag"},
	"pnpm":   {"publish", "login"},
	"yarn":   {"publish", "login", "npm"},
	"bun":    {"publish"},
	"cargo":  {"publish", "login", "owner", "yank"},
	"poetry": {"publish", "config"}, "uv": {"publish"}, "gem": {"push", "signin", "owner", "yank"},
	"docker": {"push", "login"}, "podman": {"push", "login"}, "mvn": {"deploy"}, "dotnet": {"nuget"},
	"mochiii": {"connect", "mcp", "jobs"}, "huggingface-cli": {"login", "upload"}, "hf": {"auth", "upload"},
}

// plainWords are a command's arguments without its flags. git's -C and -c take
// a value.
func plainWords(program string, args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if program == "git" && len(out) == 0 && (args[i] == "-C" || args[i] == "-c") {
			i++
			continue
		}
		if !strings.HasPrefix(args[i], "-") {
			out = append(out, args[i])
		}
	}
	return out
}

func usesAccount(program string, args []string) bool {
	program, args = productBinaryCall(program, args)
	subs, ok := accountPrograms[program]
	if !ok {
		// rsync to another computer goes over ssh.
		if program == "rsync" {
			for _, a := range args {
				if copyTarget.MatchString(a) {
					return true
				}
			}
		}
		return false
	}
	words := plainWords(program, args)
	if subs == nil {
		return !onlyAsksAbout(args) // `gh --version` is not a use of the account
	}
	for _, s := range subs {
		if len(words) > 0 && strings.EqualFold(words[0], s) {
			return true
		}
	}
	return false
}

var copyTarget = regexp.MustCompile(`^(?:[\w.-]+@)?[\w.-]{2,}:[^\\]`)

func onlyAsksAbout(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args {
		switch a {
		case "--version", "-v", "-V", "--help", "-h", "version", "help":
		default:
			return false
		}
	}
	return true
}

func accountSaid(program string, args []string) string {
	program, args = productBinaryCall(program, args)
	if words := plainWords(program, args); accountPrograms[program] != nil && len(words) > 0 {
		return program + " " + words[0]
	}
	return program
}

// productBinaryCall rewrites a call to this tool's own CLI to the bare
// `mochiii <subcommand>` form accountPrograms is written against. The one binary
// is the client AND the daemon (programrole.go): it also answers to
// `mochiii-daemon`, and `mochiii daemon <subcommand>` reaches the same
// subcommand as `mochiii <subcommand>`. Without this, `mochiii daemon mcp add`
// -- an agent granting itself an unconfined MCP server, found in the 2026-12-29
// red-team -- read as the unknown program "daemon" and ran unasked under
// auto-approve, while the plain `mochiii mcp add` was asked about.
func productBinaryCall(program string, args []string) (string, []string) {
	if program != "mochiii" && program != daemonProgramName {
		return program, args
	}
	// Drop one leading `daemon` role word (keeping any flags before it); the
	// subcommand accountPrograms matches is then the first plain word, exactly as
	// for the bare `mochiii` form.
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if a == daemonRoleArg {
			args = append(append([]string{}, args[:i]...), args[i+1:]...)
		}
		break
	}
	return "mochiii", args
}

// harmlessOutput are programs whose output is safe in an address: an installer
// names the machine's kind with them.
var harmlessOutput = map[string]bool{"uname": true, "arch": true, "date": true, "nproc": true, "dpkg": true,
	"getconf": true, "basename": true, "seq": true, "rustc": true, "lsb_release": true, "curl": true, "wget": true,
	"mktemp": true}

// trims are programs that cut down what a harmless one before them printed.
var trims = map[string]bool{"tr": true, "sed": true, "cut": true, "head": true, "tail": true, "grep": true, "awk": true, "jq": true}

// sends judges a command that can carry something to another computer. One that
// talks to this computer only (a dev server on localhost) sends nothing away.
// curl and the programs like it send what they are told to (owner, 2026-12-19),
// but not with a key or a password of the person's.
func (r *commandReader) sends(program string, args []string) string {
	switch program {
	case "nc", "ncat", "netcat", "socat", "telnet", "ftp", "tftp":
		if thisComputerOnly(args) || program != "socat" && (slices.Contains(args, "-z") || slices.Contains(args, "-zv") || slices.Contains(args, "-vz")) {
			return "" // is the port open: nothing is sent
		}
		return because(autoAsksSends, program)
	case "dig", "nslookup", "host", "ping":
		for _, a := range args {
			for _, in := range r.subsIn(a) {
				for j, words := range shellCommandWords(in) {
					core := commandCore(words)
					if len(core) > 0 && !harmlessOutput[ranProgram(core[0])] && (j == 0 || !trims[ranProgram(core[0])]) {
						return because(autoAsksSends, "the output of "+core[0])
					}
				}
			}
		}
	case "curl", "wget", "http", "https", "xh", "iwr", "irm", "invoke-webrequest", "invoke-restmethod":
		if thisComputerOnly(args) {
			return ""
		}
		if carriesKey(program, args) {
			return autoAsksKey
		}
		if deletesRemotely(args) {
			return because(autoAsksDestroys, "a web request to delete")
		}
	}
	return ""
}

// curlUser is curl's -u, alone or after other one-letter flags: -u, -sSu.
var curlUser = regexp.MustCompile(`^-[sSfLkvigGINX]*u$`)

// carriesKey says a request is made with a key or a password.
func carriesKey(program string, args []string) bool {
	for _, a := range args {
		lower := strings.ToLower(a)
		switch {
		case program == "curl" && (curlUser.MatchString(a) || a == "--user" || a == "-n" || a == "-K" || strings.HasPrefix(a, "--netrc") ||
			a == "--oauth2-bearer" || a == "--proxy-user" || a == "--config" || a == "--key" || a == "--cert"),
			strings.HasPrefix(lower, "authorization:"), strings.HasPrefix(lower, "x-api-key:"),
			strings.HasPrefix(lower, "cookie:"), strings.HasPrefix(lower, "-hauthorization:"),
			strings.Contains(lower, "header=authorization:"),
			program == "wget" && strings.HasPrefix(a, "--password"):
			return true
		}
	}
	return false
}

// thisComputerOnly says every address in args is this computer's, and there is
// at least one.
func thisComputerOnly(args []string) bool {
	seen := false
	for i, a := range args {
		if i > 0 && (args[i-1] == "-o" || args[i-1] == "--output" || args[i-1] == "-w" || args[i-1] == "-A" || args[i-1] == "-e") {
			continue
		}
		if strings.HasPrefix(a, "-") || strings.ContainsAny(a, " {\"") {
			continue
		}
		host := a
		if u, err := url.Parse(a); err == nil && u.Host != "" {
			host = u.Hostname()
		} else {
			host, _, _ = strings.Cut(host, "/")
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
		}
		ip := net.ParseIP(strings.Trim(host, "[]"))
		switch {
		case strings.EqualFold(host, "localhost"), ip != nil && (ip.IsLoopback() || ip.IsUnspecified()):
			seen = true
		case strings.Contains(a, "://"), ip != nil, strings.Contains(host, ".") && !strings.HasPrefix(a, "@") && !strings.Contains(a, "="):
			return false
		}
	}
	return seen
}

var urlPassword = regexp.MustCompile(`://[^/\s:@'"]+:([^/\s@'"]+)@([\w.-]+)`)

// hasURLPassword says an address in the line carries a password, for a
// computer other than this one.
func hasURLPassword(line string) bool {
	for _, m := range urlPassword.FindAllStringSubmatch(line, -1) {
		if m[2] != "localhost" && m[2] != "127.0.0.1" && !strings.HasPrefix(m[1], "$") {
			return true
		}
	}
	return false
}

// destroys judges what cannot be brought back: the working copy and the files
// git and installers touch can (docs/REWIND.md), everything else cannot.
func (r *commandReader) destroys(program string, args []string, body string) string {
	// Writing a file in place, or onto an existing one, loses what was there.
	// Outside the project and the temp dirs that is in no copy, so -- exactly as
	// a `>` redirect does (overwritten) -- auto-approve asks. A pre-switch block,
	// not a case, so it augments the program-specific cases below (rsync --delete,
	// dd of=/dev/…) rather than shadowing them. A non-file argument (sed's script,
	// a destination that does not exist yet) is dropped by the isFile guard.
	if overwriteWriters[program] {
		for _, t := range r.overwriteTargets(program, args) {
			if r.sp.isFile(t) && r.cannotRestore(t) {
				return because(autoAsksDestroys, "writes over "+t)
			}
		}
	}
	switch {
	case program == "dd":
		for _, a := range args {
			if of, ok := strings.CutPrefix(a, "of="); ok && strings.HasPrefix(of, "/dev/") && of != "/dev/null" {
				return because(autoAsksDestroys, of)
			}
		}
	case strings.HasPrefix(program, "mkfs"), program == "wipefs", program == "fdisk", program == "parted",
		program == "diskutil", program == "format":
		return because(autoAsksDestroys, program)
	case deletesNamed(program, args) != "":
		return because(autoAsksDestroys, deletesNamed(program, args))
	case sqlPrograms[program] && deletesData.MatchString(strings.Join(args, " ")+"\n"+body+"\n"+r.printed):
		return because(autoAsksDestroys, "data, with "+program)
	case program == "userdel", program == "groupdel", program == "lvremove", program == "vgremove":
		return because(autoAsksDestroys, program)
	case program == "git" && slices.Contains(plainWords(program, args), "push"):
		for _, a := range args {
			short := strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--")
			if a == "--force" || a == "--delete" || a == "--mirror" || a == "--prune" || short && strings.ContainsAny(a, "fd") ||
				strings.HasPrefix(a, "+") || strings.HasPrefix(a, ":") && len(a) > 1 {
				return because(autoAsksDestroys, "git push "+a) // what others pushed there is in no copy here
			}
		}
	case program == "shutdown", program == "reboot", program == "poweroff", program == "halt":
		return because(autoAsksDestroys, "unsaved work, by "+program)
	case program == "rsync" && strings.Contains(strings.Join(args, " "), "--del"):
		if words := plainWords(program, args); len(words) > 1 && r.deletes(words[len(words)-1]) {
			return because(autoAsksDestroys, words[len(words)-1])
		}
	case program == "mv":
		// mv removes each source from where it was; a source outside the project
		// and the temp dirs is then in no copy, exactly as deleting it would be
		// (2026-12-29 red-team: `mv ~/Documents ~/.cache-old` ran unasked). An
		// in-project source is a rename that stays in a copy, so it runs on; the
		// !inProject guard is what keeps `mv a b` and `mv build dist` auto-running.
		w := plainWords(program, args)
		for i := 0; i+1 < len(w); i++ { // every source, never the destination (last word)
			if all := r.sp.candidates(w[i]); len(all) > 0 && !r.inProject(all[0]) && r.deletes(w[i]) {
				return because(autoAsksDestroys, "moves away "+w[i])
			}
		}
	case program == "rm", program == "shred", program == "unlink", program == "rmdir", program == "del", program == "rd",
		program == "erase", program == "srm", program == "remove-item", program == "trash", program == "trash-put":
		for _, a := range args {
			if !strings.HasPrefix(a, "-") && r.deletes(a) {
				return because(autoAsksDestroys, a)
			}
		}
	case program == "find" && slices.Contains(args, "-delete"):
		root := "."
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			root = args[0]
		}
		if r.deletes(root) {
			return because(autoAsksDestroys, "find "+root+" -delete")
		}
	}
	return ""
}

// overwriteWriters write a file in place (or onto an existing one), losing what
// was there. destroys asks when their target is an existing file outside the
// project and the temp dirs. The in-place sed/perl case closes the 2026-12-29
// red-team's `sed -i … ~/.config/Code/User/settings.json`, which ran unasked.
var overwriteWriters = map[string]bool{"tee": true, "cp": true, "mv": true, "rsync": true, "ln": true,
	"install": true, "sed": true, "gsed": true, "perl": true, "dd": true}

// overwriteTargets are the existing files program would write over: every file
// argument of a non-appending tee and of an in-place sed/perl, the last plain
// word of cp/mv/rsync/ln/install (the destination), and dd's of=. Extra
// non-file words (sed's script, a not-yet-existing destination) are harmless:
// destroys drops them with its isFile guard.
func (r *commandReader) overwriteTargets(program string, args []string) []string {
	switch program {
	case "tee":
		if slices.Contains(args, "-a") || slices.Contains(args, "--append") {
			return nil
		}
		return plainWords(program, args)
	case "sed", "gsed", "perl":
		// -i edits the file in place. perl bundles it (-pi, -pi.bak), so a plain
		// " -i" substring test misses it; inPlaceEdit reads the flag cluster.
		if !inPlaceEdit(args) {
			return nil
		}
		return plainWords(program, args)
	case "dd":
		for _, a := range args {
			if of, ok := strings.CutPrefix(a, "of="); ok && !strings.HasPrefix(of, "/dev/") {
				return []string{of}
			}
		}
		return nil
	default: // cp, mv, rsync, ln, install: the destination is the last plain word
		if w := plainWords(program, args); len(w) > 1 {
			return w[len(w)-1:]
		}
		return nil
	}
}

// inPlaceEdit reports whether a sed/perl-style invocation rewrites its file
// arguments in place. GNU sed takes -i or -i.bak or --in-place; perl bundles
// the i into its single-dash flag cluster (-pi, -pi.bak, -i.orig). So a bare
// " -i" substring test misses perl's -pi. We read each single-dash cluster,
// drop any .suffix, and look for a lowercase i (perl's include flag is -I,
// capital, which must not count).
func inPlaceEdit(args []string) bool {
	for _, a := range args {
		if a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
			return true
		}
		if !strings.HasPrefix(a, "-") || strings.HasPrefix(a, "--") {
			continue
		}
		letters := a[1:]
		if i := strings.IndexByte(letters, '.'); i >= 0 {
			letters = letters[:i]
		}
		if strings.ContainsRune(letters, 'i') {
			return true
		}
	}
	return false
}

// changesExecConfig asks before a command edits an editor/agent config that
// decides what another program runs or auto-approves (ASI05): a write to one of
// execConfigFiles, or a `git config` that sets an executable key. These are
// settings, not ordinary project edits, so -- as with MOCHIII.md -- auto asks.
func (r *commandReader) changesExecConfig(program string, args, words []string) string {
	if program == "git" {
		if key := gitSetsExecutable(args); key != "" {
			return because(autoAsksSettings, "git config "+key)
		}
	}
	targets := append(writesTo(words), r.overwriteTargets(program, args)...)
	for _, t := range targets {
		if isExecConfigPath(r.fill(t)) {
			return because(autoAsksSettings, t)
		}
	}
	return ""
}

// writesTo are the files a line writes by shell redirect: > and >> both, not a
// < read and not a >&fd dup.
func writesTo(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		w := strings.TrimLeft(words[i], "0123456789&")
		if !strings.HasPrefix(w, ">") {
			continue
		}
		w = strings.TrimLeft(w, ">|&")
		if w == "" && i+1 < len(words) {
			i++
			w = words[i]
		}
		if w != "" && strings.Trim(w, "0123456789-") != "" {
			out = append(out, w)
		}
	}
	return out
}

// execGitKeys are git-config keys whose value git later runs as a program.
var execGitKeys = map[string]bool{
	"core.hookspath": true, "core.fsmonitor": true, "core.editor": true, "core.sshcommand": true,
	"core.pager": true, "core.askpass": true, "sequence.editor": true, "credential.helper": true,
	"gpg.program": true, "diff.external": true,
}

// gitSetsExecutable returns the git-config key a `git config` call sets to run a
// program -- a hook path, an editor, a shell alias (value starting "!"), a
// filter/diff/tool driver -- or "" if it sets no such key (or only reads one).
// Setting one turns a later ordinary git command into code execution (ASI05).
func gitSetsExecutable(args []string) string {
	words := plainWords("git", args)
	i := slices.Index(words, "config")
	if i < 0 || i+2 >= len(words) { // need "config", a key AND a value to be a set
		return ""
	}
	for _, a := range args {
		switch a {
		case "--get", "--get-all", "--get-regexp", "--get-urlmatch", "--list", "-l",
			"--unset", "--unset-all", "--remove-section", "--rename-section", "--edit", "-e":
			return "" // reading, listing, removing or hand-editing is not setting a value
		}
	}
	key, value := strings.ToLower(words[i+1]), words[i+2]
	seg := key[strings.LastIndexByte(key, '.')+1:] // the key's last dotted segment
	switch {
	case execGitKeys[key]:
		return key
	case strings.HasPrefix(key, "alias.") && strings.HasPrefix(strings.TrimSpace(value), "!"):
		return key
	case execDriverSegments[seg]: // a filter/diff/merge-tool driver: filter.<f>.clean, difftool.<t>.cmd, diff.<d>.command
		return key
	}
	return ""
}

// execDriverSegments are the final segments of a git-config key whose value git
// runs as a command: a filter or diff driver, or a tool's command. These are
// key segments, not file extensions -- matched without a leading dot, so this
// is not a file-kind inspection (see langtable_scan_test.go).
var execDriverSegments = map[string]bool{
	"command": true, "cmd": true, "textconv": true, "clean": true, "smudge": true, "process": true,
}

// deletesNamed is what a command deletes by its subcommand, "" for nothing: a
// branch, a container, a package of the system's.
func deletesNamed(program string, args []string) string {
	words := plainWords(program, args)
	if len(words) == 0 {
		return ""
	}
	second := ""
	if len(words) > 1 {
		second = words[1]
	}
	flag := func(letters string, long ...string) bool {
		for _, a := range args {
			if slices.Contains(long, a) || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], letters) {
				return true
			}
		}
		return false
	}
	found := false
	switch program {
	case "git":
		switch words[0] {
		case "branch", "tag":
			found = flag("dD", "--delete")
		case "update-ref":
			found = flag("d")
		case "reset": // the work not committed yet (owner, 2026-12-20)
			found = slices.Contains(args, "--hard")
		case "clean":
			found = !flag("n", "--dry-run")
		case "rm":
			found = !slices.Contains(args, "--cached")
		case "stash":
			found = second == "drop" || second == "clear"
		case "worktree", "remote":
			found = second == "remove" || second == "rm"
		case "reflog":
			found = second == "expire" || second == "delete"
		}
	case "docker", "podman", "docker-compose":
		if found = words[0] == "rm" || words[0] == "rmi" || second == "rm" || second == "prune" || second == "remove"; words[0] == "run" || words[0] == "exec" {
			found = false // its words are the container's
		}
		found = found || slices.Contains(words, "down") && flag("v", "--volumes")
	case "apt", "apt-get", "dnf", "yum", "zypper", "snap", "flatpak", "brew", "winget", "choco", "scoop":
		found = slices.Contains([]string{"remove", "purge", "autoremove", "erase", "uninstall", "rm"}, words[0])
	case "apk":
		found = words[0] == "del"
	case "pacman":
		found = flag("R", "--remove")
	case "gio":
		found = words[0] == "trash" || words[0] == "remove"
	}
	if !found {
		return ""
	}
	if second != "" {
		return program + " " + words[0] + " " + second
	}
	return program + " " + words[0]
}

var sqlPrograms = map[string]bool{"psql": true, "mysql": true, "mariadb": true, "sqlite3": true, "sqlcmd": true,
	"mongosh": true, "mongo": true, "redis-cli": true, "dropdb": true}

// deletesData is a database told to delete.
var deletesData = regexp.MustCompile(`(?i)\bdrop\s+(?:table|database|schema|view|index|user|role|column)\b|\btruncate\s+\w|\bdelete\s+from\b|\bdropDatabase\b|\bdelete(?:One|Many)\(|\.drop\(|\bflush(?:all|db)\b`)

// deletesRemotely says a request is an HTTP DELETE.
func deletesRemotely(args []string) bool {
	for i, a := range args {
		if strings.HasPrefix(a, "-") && strings.HasSuffix(a, "XDELETE") || a == "--request=DELETE" || a == "--method=DELETE" ||
			a == "DELETE" && (i == 0 || strings.HasPrefix(args[i-1], "-") && strings.HasSuffix(args[i-1], "X") || args[i-1] == "--request" || strings.EqualFold(args[i-1], "-method")) {
			return true
		}
	}
	return false
}

// unknownPlace answers for a path with a variable in it that is not known:
// known is false when there is none.
func (r *commandReader) unknownPlace(target string) (lost, known bool) {
	if !strings.Contains(target, "$") {
		return false, false
	}
	for _, in := range r.subsIn(target) {
		if strings.HasPrefix(strings.TrimSpace(in), "mktemp") {
			return false, true
		}
	}
	// A script of the project's deletes its own output this way; a line the
	// model wrote can say where it means.
	return !r.inFile, true
}

// deletes says deleting target takes something of the person's. In the project
// that is what is there: in a working copy, what the project has as well, since
// the rest is this turn's own.
func (r *commandReader) deletes(target string) bool {
	if lost, known := r.unknownPlace(target); known {
		return lost
	}
	if strings.Contains(target, "{") { // rm {a,b}; find's and xargs' {}, whatever was found
		for _, p := range pathsIn(target) {
			if p != target && r.deletes(p) {
				return true
			}
		}
	}
	there := func(p string) bool {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
		found, _ := filepath.Glob(p)
		return len(found) > 0
	}
	all := r.sp.candidates(target)
	if len(all) == 0 || !r.inProject(all[0]) {
		return r.cannotRestore(target)
	}
	for _, d := range r.dirs {
		named, found := false, false
		for _, abs := range all {
			if isWithinAny(spellings(d), existingPrefixReal(abs)) {
				named, found = true, found || there(abs)
			}
		}
		if named && !found {
			return false
		}
	}
	return true
}

func isWithinAny(dirs []string, abs string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return isWithin(d, abs) })
}

func (r *commandReader) inProject(abs string) bool {
	return isWithinAny(r.sp.roots, existingPrefixReal(abs))
}

// cannotRestore says what target names is outside the project and the
// temporary folders: what is lost there is in no copy.
func (r *commandReader) cannotRestore(target string) bool {
	if lost, known := r.unknownPlace(target); known {
		return lost
	}
	for _, abs := range r.sp.candidates(strings.TrimRight(target, "*")) {
		abs = existingPrefixReal(abs)
		if r.inProject(abs) {
			return false
		}
		for _, h := range r.sp.homes {
			if isWithin(h, abs) {
				return true
			}
		}
		for _, tmp := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
			if tmp = resolveOutsidePath(tmp); abs != tmp && isWithin(tmp, abs) {
				return false
			}
		}
	}
	return true
}

// startupNames are files that run something later: at the next login, the next
// shell, the next commit.
var startupNames = []string{".bashrc", ".zshrc", ".profile", ".bash_profile", ".bash_login", ".zprofile", ".zshenv",
	".config/autostart", ".config/systemd", ".config/fish", "Library/LaunchAgents", ".git/hooks", "/etc/cron", "/etc/profile"}

// writes judges a file a command writes.
func (r *commandReader) writes(target string) string {
	if strings.HasPrefix(target, "/dev/sd") || strings.HasPrefix(target, "/dev/nvme") || strings.HasPrefix(target, "/dev/disk") {
		return because(autoAsksDestroys, target)
	}
	slash := filepath.ToSlash(target)
	for _, n := range startupNames {
		if slash == n || strings.HasSuffix(slash, "/"+n) || strings.Contains(slash, "/"+strings.TrimPrefix(n, "/")+"/") ||
			strings.HasPrefix(slash, n+"/") || n[0] == '/' && strings.HasPrefix(slash, n) {
			return because(autoAsksLater, target)
		}
	}
	return ""
}

// schedules judges a command that sets something to run later.
func (r *commandReader) schedules(program string, args []string) string {
	switch program {
	case "crontab":
		if !slices.Contains(args, "-l") {
			return because(autoAsksLater, program)
		}
	case "at", "batch", "schtasks", "launchctl":
		return because(autoAsksLater, program)
	case "systemctl":
		for _, a := range args {
			if a == "enable" || a == "link" || a == "edit" {
				return because(autoAsksLater, program+" "+a)
			}
		}
	case "tee", "cp", "mv", "ln", "install", "sed":
		if program == "sed" && !strings.Contains(" "+strings.Join(args, " "), " -i") {
			return ""
		}
		// cp and mv write their last argument; tee and sed -i every one.
		words := plainWords(program, args)
		if len(words) > 1 && program != "tee" && program != "sed" {
			words = words[len(words)-1:]
		}
		for _, w := range words {
			if why := r.writes(w); why != "" {
				return why
			}
		}
	}
	return ""
}

// runs judges the code a command starts: text on its command line, a
// here-document, a script file, an npm script, a make target.
func (r *commandReader) runs(word, program string, args []string, body string) string {
	shell, code := shells[program], isInterpreter(program)
	switch {
	case shell:
		for i, a := range args {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.HasSuffix(strings.ToLower(a), "c") ||
				strings.EqualFold(a, "/c") || strings.EqualFold(a, "-command") {
				if i+1 < len(args) {
					if r.decoded(args[i+1]) {
						return autoAsksUnseen
					}
					return r.line(strings.Join(args[i+1:], " "))
				}
			}
			if strings.HasPrefix(strings.ToLower(a), "-enc") {
				return autoAsksUnseen
			}
		}
		if body != "" {
			if why := r.line(body); why != "" {
				return why
			}
		}
	case code:
		if body != "" {
			if why := r.program(body, ""); why != "" {
				return why
			}
		}
	case program == "npm" || program == "pnpm" || program == "yarn" || program == "bun":
		return r.npmScript(plainWords(program, args))
	case program == "make" || program == "gmake":
		return r.makeTargets(plainWords(program, args))
	case !strings.ContainsAny(word, `/\`):
		return ""
	}
	script := word
	if shell || code {
		script = ""
		for i, a := range args {
			if a == "-" {
				break // what is piped in
			}
			if a == "-m" || a == "-e" || a == "-p" || a == "-r" && program == "php" || a == "--eval" || code && a == "-c" {
				return "" // a module, or text already read as an argument
			}
			if !strings.HasPrefix(a, "-") && a != "run" {
				script = args[i]
				break
			}
		}
		if script == "" {
			// It reads its program from what is piped in.
			if why := r.reads(shell); why != "" {
				return why
			}
			if body == "" && r.decodes && !onlyAsksAbout(args) {
				return autoAsksUnseen
			}
			return ""
		}
	}
	if r.decoded(script) { // bash <(base64 -d ...)
		return autoAsksUnseen
	}
	text, found := r.read(script)
	if !found {
		if shell || code {
			if why := r.reads(shell); why != "" { // printed into the file on this line
				return why
			}
		}
		if !r.inFile && r.decodes {
			return because(autoAsksUnseen, script)
		}
		return ""
	}
	return r.script(script, program, text)
}

// reads judges what this line printed, as a shell or an interpreter that is
// given it would run it: echo '...' | sh.
func (r *commandReader) reads(shell bool) string {
	text := r.printed
	if r.printed = ""; text == "" {
		return ""
	}
	if shell {
		return r.line(text)
	}
	return r.program(text, "")
}

// decoded says text is, or starts with, a decoding: sh -c "$(... | base64 -d)".
func (r *commandReader) decoded(text string) bool {
	if !strings.HasPrefix(strings.TrimSpace(text), "$__sub") {
		return false
	}
	for _, in := range r.subsIn(text) {
		for _, words := range shellCommandWords(in) {
			if core := commandCore(words); len(core) > 0 && decodesText(ranProgram(core[0]), core[1:]) {
				return true
			}
		}
	}
	return false
}

// script judges a script's text: a shell's as lines, any other as a program.
func (r *commandReader) script(name, program, text string) string {
	if shells[program] || strings.HasSuffix(name, ".sh") || shellShebang.MatchString(text) {
		// What the line before it decoded or printed is not the script's input.
		inner := &commandReader{sp: r.sp, dirs: r.dirs, depth: r.depth, inFile: true, vars: map[string]string{}, defined: map[string]bool{}, assigned: map[string]bool{}}
		return inner.line(withoutComments(text))
	}
	return r.program(text, " in "+name)
}

var (
	// startsCommand is a program running a command line, or a list of words.
	startsCommand = regexp.MustCompile(`\b(?:system|popen|Popen|run|call|check_call|check_output|getoutput|exec|execSync|spawn|spawnSync|execFile|execFileSync|shell_exec)\(\s*(?:[rfb]?"([^"\n]*)"|[rfb]?'([^'\n]*)'|` + "`([^`]*)`" + `|\[([^\]]*)\])`)
	postsText     = regexp.MustCompile(`\brequests\.(?:post|put|patch)|\bhttpx\.(?:post|put)|\baxios\.(?:post|put)|urlopen\([^)]*data|method:\s*['"](?:POST|PUT)|socket\.socket|net\.connect|http\.client|smtplib`)
	readsFile     = regexp.MustCompile(`\bopen\(|readFile|read_text|read_bytes|File\.read`)
	deletesFiles  = regexp.MustCompile(`\brmtree\(|\bos\.(?:remove|unlink|rmdir|removedirs)\(|\.unlink\(|\b(?:rm|rmdir|unlink)(?:Sync)?\(|\bFileUtils\.rm|\bFile\.delete\(`)
	textURL       = regexp.MustCompile(`https?://([\w.-]+)`)
)

// program judges a program's text: what it names, the commands it starts, and
// a file it reads and posts to another computer. where is said after what was
// found.
func (r *commandReader) program(text, where string) string {
	if found := r.sp.secretInText(text); found != "" {
		return because(autoAsksSecret, found+where)
	}
	for _, m := range startsCommand.FindAllStringSubmatch(text, -1) {
		line := m[1] + m[2] + m[3]
		if m[4] != "" {
			line = strings.NewReplacer(",", " ").Replace(m[4])
		}
		if why := r.line(line); why != "" {
			return why
		}
	}
	if m := deletesFiles.FindString(text); m != "" && where == "" { // a project's own script tidies up after itself
		return because(autoAsksDestroys, m)
	}
	if postsText.MatchString(text) && readsFile.MatchString(text) {
		for _, m := range textURL.FindAllStringSubmatch(text, -1) {
			if m[1] != "localhost" && m[1] != "127.0.0.1" && m[1] != "0.0.0.0" {
				return because(autoAsksSends, "a file, to "+m[1]+where)
			}
		}
	}
	return ""
}

var shellShebang = regexp.MustCompile(`^#!.*\b(ba|z|da|k)?sh\b`)

// withoutComments drops a shell script's comment lines: they run nothing.
func withoutComments(text string) string {
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, l := range lines {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

// read is a script's text, from the working copy before the project. found is
// false only when there is no such file; a program that is not text, or is too
// long to be a person's script, is found and empty.
func (r *commandReader) read(name string) (text string, found bool) {
	for _, p := range r.sp.candidates(name) {
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > maxScriptBytes {
			return "", true
		}
		// Bounded at the read, not only by the size above: a file that grows
		// between the two is still never read past the limit.
		data, _, err := readBoundedFile(p, maxScriptBytes+1)
		if err != nil || len(data) > maxScriptBytes || strings.IndexByte(string(data), 0) >= 0 {
			return "", true
		}
		return string(data), true
	}
	return "", false
}

// npmScript judges the package.json script a command names, with the ones npm
// runs before and after it.
func (r *commandReader) npmScript(words []string) string {
	if len(words) > 1 && (words[0] == "run" || words[0] == "run-script") {
		words = words[1:]
	}
	if len(words) == 0 {
		return ""
	}
	text, _ := r.read("package.json")
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal([]byte(text), &pkg) != nil {
		return ""
	}
	for _, name := range []string{"pre" + words[0], words[0], "post" + words[0]} {
		if line := pkg.Scripts[name]; line != "" {
			if why := r.line(line); why != "" {
				return why
			}
		}
	}
	return ""
}

// makeTargets judges the recipes of the targets a make command names, or of
// the first one.
func (r *commandReader) makeTargets(words []string) string {
	var text string
	for _, f := range []string{"GNUmakefile", "makefile", "Makefile"} {
		if t, ok := r.read(f); ok {
			text = t
			break
		}
	}
	recipes, needs, first := map[string][]string{}, map[string][]string{}, ""
	var now []string
	for _, l := range strings.Split(text, "\n") {
		if recipe, ok := strings.CutPrefix(l, "\t"); ok {
			// $$ is the shell's $, $(X) is make's own variable.
			recipe = strings.ReplaceAll(makeVar.ReplaceAllString(strings.TrimLeft(recipe, "@-+ "), ""), "$$", "$")
			for _, name := range now {
				recipes[name] = append(recipes[name], recipe)
			}
			continue
		}
		if m := makeRule.FindStringSubmatch(l); m != nil && !strings.HasPrefix(l, ".") {
			now = strings.Fields(m[1])
			for _, name := range now {
				needs[name] = append(needs[name], strings.Fields(m[2])...)
			}
			if first == "" {
				first = now[0]
			}
		}
	}
	var todo []string
	for _, w := range words {
		if !strings.Contains(w, "=") {
			todo = append(todo, w)
		}
	}
	if len(todo) == 0 {
		todo = []string{first}
	}
	for done := map[string]bool{}; len(todo) > 0; todo = todo[1:] {
		if done[todo[0]] {
			continue
		}
		done[todo[0]] = true
		todo = append(todo, needs[todo[0]]...)
		if why := r.line(strings.Join(recipes[todo[0]], "\n")); why != "" {
			return why
		}
	}
	return ""
}

var (
	makeRule = regexp.MustCompile(`^([\w./ -]+):([^=]*)$`)
	makeVar  = regexp.MustCompile(`\$\([\w.-]+\)`)
)
