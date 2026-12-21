package mcp

import "testing"

// A built-in says where its calls run (Builtin.WorkDir); any other tool, and a
// built-in that does not say, runs nowhere in particular.
func TestWorkDirIsTheBuiltinsOwn(t *testing.T) {
	r := NewRegistry(mapPolicy{}, 0)
	exec := newBuiltin("run_command")
	exec.WorkDir = func() string { return "/stage/turn" }
	for _, b := range []Builtin{exec, newBuiltin("read_file")} {
		if err := r.RegisterBuiltin(b); err != nil {
			t.Fatalf("RegisterBuiltin: %v", err)
		}
	}
	for qualified, want := range map[string]string{
		Tool{Server: BuiltinServerName, Name: "run_command"}.QualifiedName():  "/stage/turn",
		Tool{Server: BuiltinServerName, Name: "read_file"}.QualifiedName():    "",
		Tool{Server: BuiltinServerName, Name: "no_such_tool"}.QualifiedName(): "",
		Tool{Server: "notes", Name: "run_command"}.QualifiedName():            "",
		"not a qualified name": "",
	} {
		if got := r.WorkDir(qualified); got != want {
			t.Errorf("WorkDir(%q) = %q, want %q", qualified, got, want)
		}
	}
}
