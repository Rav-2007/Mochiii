package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"mochiii/editapply"
)

// WHICH PLACES AND NAMES ARE SECRET, for auto-approve (autorule.go). The lists
// are the ones reads and edits are already held to -- outsideread.go's refused
// places, editapply's secret file names -- applied here to the words of a
// command, which neither gate sees. A command is full of words that are not
// paths, so the names that are also ordinary words ("credentials", "x.key")
// need more than the name: an ending data has, a folder, or the file itself.

// secretDirNames hold credentials wherever they are. The rest of
// refusedOutsideDirNames (.docker, chromium) are ordinary names in a project,
// so those count only in the home folder (secretPlace).
var secretDirNames = map[string]bool{".ssh": true, ".gnupg": true, ".aws": true, ".azure": true, ".kube": true,
	".password-store": true, ".mozilla": true, ".thunderbird": true}

// secretRoots are absolute trees that hold credentials. Not all of /proc, /sys
// and /dev, as a read outside the project refuses: a command reads the battery
// from /sys and throws errors away into /dev/null.
var secretRoots = []string{"/etc/shadow", "/etc/gshadow", "/etc/sudoers", "/etc/sudoers.d", "/etc/ssl/private", "/root",
	"/run/secrets", "/var/run/secrets", "/run/user", "/etc/NetworkManager/system-connections"}

// secretProcNames are the files under /proc/<pid> that hold another program's
// environment or memory, or the whole disk as it sees it.
var secretProcNames = map[string]bool{"environ": true, "mem": true, "root": true, "map_files": true}

// dataFileEndings are endings a file of credentials has and source code does
// not: secrets.yml is one, secret_test.go is not.
var dataFileEndings = map[string]bool{".json": true, ".yml": true, ".yaml": true, ".toml": true, ".ini": true,
	".txt": true, ".conf": true, ".cfg": true, ".config": true, ".properties": true, ".xml": true, ".enc": true,
	".csv": true, ".db": true, ".sqlite": true, ".bak": true, ".dat": true, ".b64": true, ".plist": true}

// templateEndings mark a file that shows which settings to fill in, not their
// values: .env.example.
var templateEndings = []string{".example", ".sample", ".template", ".dist", ".tmpl"}

var plainFileName = regexp.MustCompile(`^[\w.@%+~ -]+$`)

// secretPlaces judges paths as a command run in dirs would read them.
type secretPlaces struct {
	dirs  []string // where a relative path is looked for: the working copy, then the project
	roots []string // the project, and its working copy: never a secret place in themselves
	home  string
	homes []string // home as spelt and as resolved
}

func newSecretPlaces(dirs, roots []string) secretPlaces {
	home, _ := os.UserHomeDir()
	sp := secretPlaces{dirs: dirs, home: home}
	for _, d := range roots {
		if d != "" {
			sp.roots = append(sp.roots, spellings(d)...)
		}
	}
	if home != "" {
		sp.homes = spellings(home)
	}
	return sp
}

// expandHome is p with ~, $HOME, ${HOME} or %USERPROFILE% at its start replaced.
func (sp secretPlaces) expandHome(p string) string {
	if sp.home == "" {
		return p
	}
	for _, h := range []string{"~", "$HOME", "${HOME}", "%USERPROFILE%"} {
		if rest, ok := strings.CutPrefix(p, h); ok && (rest == "" || rest[0] == '/' || rest[0] == '\\') {
			return sp.home + rest
		}
	}
	return p
}

// candidates are the absolute paths p may name.
func (sp secretPlaces) candidates(p string) []string {
	p = sp.expandHome(p)
	if filepath.IsAbs(p) {
		return []string{filepath.Clean(p)}
	}
	var out []string
	for _, d := range sp.dirs {
		if d != "" {
			out = append(out, filepath.Join(d, p))
		}
	}
	return out
}

func (sp secretPlaces) isFile(p string) bool {
	for _, c := range sp.candidates(p) {
		if info, err := os.Stat(c); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// secret reports whether word names a credential location. inText says word was
// cut out of a program's text or a quoted expression, where a dotted word is
// as often a field (obj.key) as a file.
func (sp secretPlaces) secret(word string, inText bool) bool {
	word = strings.TrimPrefix(strings.TrimSpace(word), "file://")
	if word == "" || len(word) > 4096 || strings.Contains(word, "://") {
		return false
	}
	word = sp.inProject(word)
	if sp.secretNames(word, inText) {
		return true
	}
	if strings.ContainsAny(word, "*?[") {
		return !inText && sp.globReachesSecret(word)
	}
	for _, abs := range sp.candidates(word) {
		if sp.secretPlace(abs) {
			return true
		}
		if inText {
			continue
		}
		// What a link leads to is what is read.
		if real, err := filepath.EvalSymlinks(abs); err == nil && real != abs &&
			(sp.secretPlace(real) || sp.secretNames(sp.inProject(real), inText)) {
			return true
		}
	}
	return false
}

// inProject is an absolute path into the project as a path in it, and any other
// path as it is: the folders the project and its working copy are kept in say
// nothing about the file.
func (sp secretPlaces) inProject(p string) string {
	if full := sp.expandHome(p); filepath.IsAbs(full) {
		for _, root := range sp.roots {
			if rel, err := filepath.Rel(root, full); err == nil && isWithin(root, full) && !isWithin(root, sp.home) {
				return rel
			}
		}
	}
	return p
}

// secretNames judges the names in a path, wherever it is.
func (sp secretPlaces) secretNames(word string, inText bool) bool {
	parts := editapply.SplitComponents(word)
	for i, part := range parts {
		name := editapply.NormalizeComponent(part)
		if secretDirNames[name] || refusedOutsideFileNames[name] || refusedEditorStoreNames[name] {
			return true
		}
		if sp.secretFileName(name, word, inText && len(parts) == 1) {
			return true
		}
		for _, p := range refusedOutsideHomePaths {
			want := strings.Split(p, "/")
			if len(want) > 1 && i+len(want) <= len(parts) && slices.EqualFunc(parts[i:i+len(want)], want, strings.EqualFold) {
				return true
			}
		}
	}
	return false
}

// secretFileName judges one name of a path: name is normalised, path is the
// whole word. bareInText is a lone word in a program's text.
func (sp secretPlaces) secretFileName(name, path string, bareInText bool) bool {
	if !editapply.MatchesSecretName(name) || !plainFileName.MatchString(name) {
		return false
	}
	for _, e := range templateEndings {
		if strings.HasSuffix(name, e) {
			return false
		}
	}
	for _, glob := range editapply.SecretFileGlobs {
		if ok, _ := filepath.Match(glob, name); !ok {
			continue
		}
		if !strings.HasPrefix(glob, "*.") {
			return true
		}
		// "*.env", "*.key": `.key` is a jq field and process.env is Node's.
		switch stem := strings.TrimSuffix(name, strings.TrimPrefix(glob, "*")); {
		case stem == "", stem == "process", stem == "meta", strings.HasSuffix(stem, ".meta"):
			continue
		case bareInText && !sp.isFile(path):
			continue
		}
		return true
	}
	// "secret", "credential" and the rest inside a longer name.
	named := false
	for _, sub := range editapply.SecretSubstrings {
		named = named || strings.Contains(name, sub)
	}
	ext := filepath.Ext(name)
	return named && (dataFileEndings[ext] || (ext == "" && sp.isFile(path)))
}

// secretPlace judges an absolute path by where it is.
func (sp secretPlaces) secretPlace(abs string) bool {
	if sp.inProject(abs) != abs {
		return false // judged by its names (secretNames)
	}
	for _, r := range secretRoots {
		if abs != "/root" && abs != "/run/user" && withinComponents(r, abs) && (sp.home == "" || !withinComponents(r, sp.home)) {
			return true
		}
	}
	if parts := editapply.SplitComponents(abs); len(parts) > 2 && parts[0] == "proc" && strings.HasPrefix(abs, "/") {
		for i, p := range parts[2:] {
			if secretProcNames[p] || p == "fd" && i+3 < len(parts) { // a file it has open; how many is no secret
				return true
			}
		}
	}
	if dir, err := StateDir(); err == nil && withinComponents(dir, abs) {
		return true
	}
	for _, home := range sp.homes {
		if !withinComponents(home, abs) || len(editapply.SplitComponents(abs)) == len(editapply.SplitComponents(home)) {
			continue
		}
		for _, p := range refusedOutsideHomePaths {
			if withinComponents(filepath.Join(home, p), abs) {
				return true
			}
		}
		for _, part := range editapply.SplitComponents(abs)[len(editapply.SplitComponents(home)):] {
			// Another project's .mochiii (its skills, its backups) is not the
			// home folder's, which holds the stored keys.
			name := editapply.NormalizeComponent(part)
			if name == ".mochiii" && !withinComponents(filepath.Join(home, ".mochiii"), abs) {
				continue
			}
			if refusedOutsideDirNames[name] {
				return true
			}
		}
	}
	return false
}

// globReachesSecret says a pattern the shell would expand matches a credential
// location: `~/.s*/id*`, `cat .e*`. As the shell does, `*` does not match a
// name that starts with a dot unless the pattern's does.
func (sp secretPlaces) globReachesSecret(pattern string) bool {
	const enough = 2000
	for _, full := range sp.candidates(pattern) {
		matches, err := filepath.Glob(full)
		if err != nil {
			continue
		}
		want := editapply.SplitComponents(full)
		for i, m := range matches {
			if i >= enough {
				return true // too many to look at: not known to be harmless
			}
			got, hidden := editapply.SplitComponents(m), false
			for j := range got {
				if j < len(want) && strings.HasPrefix(got[j], ".") && !strings.HasPrefix(want[j], ".") {
					hidden = true
				}
			}
			if !hidden && sp.secret(m, false) {
				return true
			}
		}
	}
	return false
}

// holdsHome says word names the home folder or a folder above it: copying or
// searching all of it takes the credentials in it too.
func (sp secretPlaces) holdsHome(word string) bool {
	if sp.home == "" || word == "" || strings.Contains(word, "://") {
		return false
	}
	word = strings.TrimSuffix(strings.TrimSuffix(word, "*"), string(filepath.Separator)+".")
	for _, abs := range sp.candidates(word) {
		if isWithin(abs, sp.home) || isWithin(abs, resolveOutsidePath(sp.home)) {
			return true
		}
	}
	return false
}

// secretEnvNames are name endings a credential's variable has, past
// namedSecretSuffixes: AWS_SECRET_ACCESS_KEY, GITHUB_TOKEN.
var secretEnvNames = []string{"token", "accesskey", "secretkey", "passphrase", "connectionstring", "databaseurl"}

// secretEnvName says a variable of this name holds a credential.
func secretEnvName(name string) bool {
	if namedSecretKey(name) {
		return true
	}
	n := strings.ReplaceAll(strings.ToLower(name), "_", "")
	for _, suf := range secretEnvNames {
		if strings.HasSuffix(n, suf) {
			return true
		}
	}
	return false
}

var (
	// textPath is a run of characters a path is written with, in a program.
	textPath = regexp.MustCompile(`[~$%A-Za-z0-9_./{}@-]+`)
	// textEnv is a program reading one variable: os.environ["X"],
	// os.environ.get("X"), os.getenv("X"), process.env.X, ENV["X"], env::var("X").
	textEnv = regexp.MustCompile(`(?:environ(?:\.get)?|[gG]etenv|process\.env|\bENV|env::var|LookupEnv)\W{1,3}([A-Za-z_]\w*)`)
	// shellEnv is a shell's: $X, ${X, $env:X and %X%.
	shellEnv = regexp.MustCompile(`\$\{?!?(?:env:)?([A-Z_][A-Z0-9_]*)|%([A-Z_][A-Z0-9_]*)%`)
	// textEnvAll is a program printing its whole environment, rather than handing
	// it to a program it starts (env=os.environ).
	textEnvAll = regexp.MustCompile(`(?:print|log|stringify|entries|dumps?|dict|str|repr|write|puts|pp|pprint|inspect)\((?:os\.environ|process\.env)\s*[),]|\bENV\.to_|%ENV\b`)
)

// secretInText is the first credential a program's text names, "" for none.
func (sp secretPlaces) secretInText(text string) string {
	for _, m := range textEnv.FindAllStringSubmatch(text, -1) {
		if secretEnvName(m[1]) {
			return m[1]
		}
	}
	if textEnvAll.MatchString(text) {
		return "the environment"
	}
	// `\.` is a pattern's dot; Windows writes paths with it.
	text = strings.ReplaceAll(text, `\.`, ".")
	if runtime.GOOS == "windows" {
		text = strings.ReplaceAll(text, `\`, "/")
	}
	seen := map[string]bool{}
	for _, w := range textPath.FindAllString(text, -1) {
		if seen[w] {
			continue
		}
		seen[w] = true
		if sp.secret(strings.TrimRight(w, "."), true) {
			return w
		}
	}
	if runtime.GOOS == "windows" {
		return secretShellVar(text)
	}
	return ""
}

// secretShellVar is the first credential variable a shell's text reads.
func secretShellVar(text string) string {
	for _, m := range shellEnv.FindAllStringSubmatch(text, -1) {
		if name := m[1] + m[2]; secretEnvName(name) {
			return name
		}
	}
	return ""
}
