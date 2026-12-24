package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A SEARCH FROM THE HOME FOLDER LOOKS AT THE USER'S FILES (homeskip.go): grep
// and find_files from the root leave applications' data out and say so; one
// started inside it searches it; a project folder elsewhere is not skipped.
func TestASearchFromTheHomeFolderLeavesAppDataOut(t *testing.T) {
	s, home := stageProject(t, map[string]string{
		"AppData/Local/cache.txt":  "needle in app data\n",
		".npm/_cacache/index.txt":  "needle in a hidden folder\n",
		"Library/Prefs/x.txt":      "needle in Library\n",
		"go/pkg/mod/m/x.go":        "needle in the module cache\n",
		"my-app/src/App.js":        "needle in the app\n",
		"Documents/.hidden/n.txt":  "needle deeper down\n",
		".bashrc":                  "needle in a file\n",
		"go/src/tool/main.go":      "needle in go/src\n",
		"Projects/Library/lib.txt": "needle in a project's Library\n",
	})
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	out, _ := grepIn(t, s, context.Background(), map[string]any{"pattern": "needle"})
	for _, want := range []string{"my-app/src/App.js", "Documents/.hidden/n.txt", ".bashrc", "go/src/tool/main.go",
		"Projects/Library/lib.txt", "was not searched"} {
		if !strings.Contains(out, want) {
			t.Errorf("grep from the home folder lacks %q:\n%s", want, out)
		}
	}
	for _, skipped := range []string{"AppData", ".npm", "Library/Prefs", "go/pkg"} {
		if strings.Contains(out, skipped+"/") {
			t.Errorf("grep from the home folder searched %s:\n%s", skipped, out)
		}
	}
	if out, _ := grepIn(t, s, context.Background(), map[string]any{"pattern": "needle", "path": "AppData"}); !strings.Contains(out, "cache.txt") {
		t.Errorf("a search started inside AppData did not search it:\n%s", out)
	}

	raw, _ := json.Marshal(map[string]any{"pattern": "*.txt"})
	res, err := s.builtinFindFiles(context.Background(), raw)
	if err != nil || strings.Contains(res.Content, "AppData/") || !strings.Contains(res.Content, "was not searched") {
		t.Errorf("find_files from the home folder: %v\n%s", err, res.Content)
	}
}

// Anywhere else nothing is skipped: a project's own Library or .config is its code.
func TestASearchOutsideTheHomeFolderSkipsNothing(t *testing.T) {
	s, root := stageProject(t, map[string]string{"Library/x.txt": "needle\n", ".config/y.txt": "needle\n"})
	t.Setenv("HOME", filepath.Join(os.TempDir(), "elsewhere-not-a-parent"))
	t.Setenv("USERPROFILE", filepath.Join(os.TempDir(), "elsewhere-not-a-parent"))
	out, _ := grepIn(t, s, context.Background(), map[string]any{"pattern": "needle"})
	if !strings.Contains(out, "Library/x.txt") || !strings.Contains(out, ".config/y.txt") || strings.Contains(out, "not searched") {
		t.Errorf("a project's own folders were skipped (%s):\n%s", root, out)
	}
}

func TestTheSkipperOnlyActsAtTheHomeFolder(t *testing.T) {
	home := t.TempDir()
	a := appDataSkipperFor(home, home)
	for rel, want := range map[string]bool{"AppData": true, ".cache": true, "Library": true, "go/pkg": true,
		"Documents": false, "my-app": false, "Documents/.git": false, "my-app/Library": false} {
		if got := a.skips(filepath.FromSlash(rel)); got != want {
			t.Errorf("at the home folder, skips(%s) = %v", rel, got)
		}
	}
	// A root that holds the home folder skips relative to it.
	outer := appDataSkipperFor(filepath.Dir(home), home)
	if !outer.skips(filepath.Join(filepath.Base(home), "AppData")) || outer.skips("AppData") {
		t.Error("a root holding the home folder skipped the wrong AppData")
	}
	if appDataSkipperFor(filepath.Join(home, "proj"), home).active() {
		t.Error("a project inside the home folder skips its folders")
	}
}
