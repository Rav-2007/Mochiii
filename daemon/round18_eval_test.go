//go:build eval

package main

// ROUND 18 (docs/SWARM_DESIGN.md, "Amendment: Round 18 runs on GitHub
// Actions"): the grading step of one trial, run by scripts/round18/trial.sh
// on the job's machine, and the check that Round 18's two new tasks measure
// something.
//
// The trial itself runs through the real command line, not in this process,
// so both arms meet Mochiii as a person does; this only warms the sandbox
// before the clock starts and grades the project after, with the task's hidden
// tests, exactly as the task-success eval grades.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"mochiii/daemon/mcp"
	"mochiii/editapply"
)

// round18NewSpecs are the two tasks Round 18 adds to the wide set, written
// before the run to split cleanly: four endpoints that share nothing, and one
// rule repaired in four packages.
var round18NewSpecs = []taskSpec{
	{name: "wide_four_endpoints", goProject: true, mode: "task"},
	{name: "wide_rule_four_packages", goProject: true, mode: "fix"},
}

func round18Spec(name string) (taskSpec, bool) {
	for _, s := range slices.Concat(wideTaskSpecs, round18NewSpecs) {
		if s.name == name {
			return s, true
		}
	}
	return taskSpec{}, false
}

// TestRound18Step is one step of a trial, chosen by R18_STEP:
//
//	warm   build and test the starting project in the sandbox, so its build
//	       cache is warm before the clock starts (and the project is sound)
//	grade  add the task's hidden tests and grade; prints one line,
//	       ROUND18_GRADE {"pass":…,"reason":…}
//
// R18_DIR is the trial's project, R18_TASK its task. A machine with no working
// sandbox fails with NO SANDBOX, which the trial records as VOID.
func TestRound18Step(t *testing.T) {
	step, dir := os.Getenv("R18_STEP"), os.Getenv("R18_DIR")
	if step == "" {
		t.Skip("R18_STEP is unset: scripts/round18/trial.sh runs this")
	}
	if !mcp.BwrapUsable() && !mcp.DockerUsable(mcp.SandboxConfig{Image: sandboxExecImage()}) && !mcp.LandlockUsable() {
		t.Fatal("NO SANDBOX: no sandbox backend on this machine can execute, so nothing can be graded")
	}
	switch step {
	case "warm":
		warmSandbox(t, dir)
	case "grade":
		spec, ok := round18Spec(os.Getenv("R18_TASK"))
		if !ok {
			t.Fatalf("no Round 18 task %q", os.Getenv("R18_TASK"))
		}
		why := gradeTask(spec, dir)
		line, _ := json.Marshal(map[string]any{"pass": why == "", "reason": why})
		fmt.Println("ROUND18_GRADE " + string(line))
	default:
		t.Fatalf("no step %q", step)
	}
}

// TestRound18FixturesAreValid holds the two new tasks to what
// TestTaskFixturesAreValid holds the others to: the untouched project fails,
// its hidden tests fail on their own, and the reference solution, put in
// through the edit path, passes.
func TestRound18FixturesAreValid(t *testing.T) {
	for _, spec := range round18NewSpecs {
		t.Run(spec.name, func(t *testing.T) {
			if _, err := os.Stat(filepath.Join(taskFixtureRoot, spec.name, "task.txt")); err != nil {
				t.Fatalf("task.txt: %v", err)
			}
			if why := gradeTask(spec, freshTaskWorkspace(t, spec.name)); why == "" {
				t.Fatal("the untouched project already passes; this task measures nothing")
			} else {
				t.Logf("untouched fails as it should: %s", why)
			}
			bare := taskSpec{name: spec.name, goProject: spec.goProject}
			if why := gradeTask(bare, freshTaskWorkspace(t, spec.name)); why == "" {
				t.Fatal("the hidden tests pass on the untouched project; they test nothing")
			}
			dir := freshTaskWorkspace(t, spec.name)
			solution := filepath.Join(taskFixtureRoot, spec.name, "solution")
			var blocks []editapply.EditBlock
			_ = filepath.WalkDir(solution, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, _ := filepath.Rel(solution, path)
				after, _ := os.ReadFile(path)
				before, _ := os.ReadFile(filepath.Join(dir, rel))
				blocks = append(blocks, editapply.EditBlock{FilePath: filepath.ToSlash(rel),
					Search: string(before), Replace: string(after)})
				return nil
			})
			if refused := applyProposals(dir, blocks); refused != 0 {
				t.Fatalf("%d of the solution's edits were refused", refused)
			}
			if why := gradeTask(spec, dir); why != "" {
				t.Fatalf("the reference solution fails: %s", why)
			}
		})
	}
}
