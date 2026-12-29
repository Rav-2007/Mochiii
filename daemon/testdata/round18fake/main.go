// Command round18fake is Round 18's scripted model (docs/SWARM_DESIGN.md,
// "Amendment: Round 18 runs on GitHub Actions"): an OpenAI-compatible server
// on this machine that replays one task's reference solution, so Run 0 proves
// the whole harness -- the build, both arms through the real command line, the
// grading and the records -- with no key and at no cost.
//
// It plays every part a trial meets:
//
//   - a swarm's master plans one unit that owns every file the solution
//     changes, with `go test ./...` as its check, starts it when the board
//     says it is ready (a lean swarm has started it already), and finishes
//     when it is done;
//   - a writer, an integrator and a long task (the L arm) each propose the
//     solution's files, run the check in the sandbox, and finish -- again,
//     should a finish be held;
//   - the goal check (daemon/goalcheck.go) finds the work meets the goal,
//     but in gapsTask, where its first answer lists a gap, so Run 0 takes
//     both the held finish and the swarm's goal review;
//   - anything else (a title, a probe) gets a short answer.
//
// It counts each agent's calls itself, so a writer's later segments carry on
// where the earlier ones stopped.
//
//	go build -o round18fake ./testdata/round18fake
//	round18fake -fixture testdata/tasks/<task> -base testdata/wide-base -addr-file addr.txt
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var (
	writerRe = regexp.MustCompile(`YOU ARE ([WI][0-9]+), (?:ONE WRITER|THE INTEGRATOR)`)
	readyRe  = regexp.MustCompile(`ready to start: ([^\n]+)`)
)

// check is the one command every part runs: a build-and-test the sandbox runs
// (sandbox_exec takes go), and an unattended swarm accepts as a unit's check.
const check = "go test ./..."

// goalCheckPrefix is how the goal check's system message starts
// (daemon/goalcheck.go goalCheckRule).
const goalCheckPrefix = "YOU CHECK FINISHED WORK AGAINST ITS GOAL"

// gapsTask is the task whose first goal check finds a gap.
const gapsTask = "wide_four_endpoints"

type edit struct{ path, search, replace string }

type fake struct {
	edits []edit
	gaps  bool // the next goal check lists a gap (gapsTask, once)

	mu       sync.Mutex
	calls    map[string]int
	finished bool // the master has said finish: what it says after that is its answer
}

func main() {
	fixture := flag.String("fixture", "", "the task's fixture folder (testdata/tasks/<task>)")
	base := flag.String("base", "", "the project the task's workspace goes over (testdata/wide-base), if any")
	addrFile := flag.String("addr-file", "", "write the server's base URL here once it listens")
	flag.Parse()
	if *fixture == "" || *addrFile == "" {
		log.Fatal("round18fake: -fixture and -addr-file are required")
	}
	edits, err := solutionEdits(*fixture, *base)
	if err != nil {
		log.Fatalf("round18fake: %v", err)
	}
	f := &fake{edits: edits, calls: map[string]int{}, gaps: filepath.Base(filepath.Clean(*fixture)) == gapsTask}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	url := "http://" + ln.Addr().String() + "/v1"
	if err := os.WriteFile(*addrFile, []byte(url+"\n"), 0o644); err != nil {
		log.Fatal(err)
	}
	log.Printf("round18fake: %d edit(s), listening on %s", len(edits), url)
	log.Fatal(http.Serve(ln, f))
}

// solutionEdits are the solution's files as whole-file edits: from the file the
// trial's project starts with (the workspace over the base), or from nothing.
func solutionEdits(fixture, base string) ([]edit, error) {
	sol := filepath.Join(fixture, "solution")
	var out []edit
	err := filepath.WalkDir(sol, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(sol, p)
		want, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		start := ""
		for _, root := range []string{filepath.Join(fixture, "workspace"), base} {
			if root == "" {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(root, rel)); err == nil {
				start = string(b)
				break
			}
		}
		if start != string(want) {
			out = append(out, edit{path: filepath.ToSlash(rel), search: start, replace: string(want)})
		}
		return nil
	})
	if err == nil && len(out) == 0 {
		err = fmt.Errorf("%s changes nothing", sol)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, err
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// text is a message's content, as a string or as an array of text parts.
func (m message) text() string {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(m.Content, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"scripted","object":"model"}]}`)
		return
	}
	var req struct {
		Messages []message `json:"messages"`
		Tools    []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	body, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sys, last := "", ""
	if len(req.Messages) > 0 {
		if req.Messages[0].Role == "system" {
			sys = req.Messages[0].text()
		}
		last = req.Messages[len(req.Messages)-1].text()
	}
	tools := map[string]bool{}
	for _, t := range req.Tools {
		tools[t.Function.Name] = true
	}
	var lines []string
	switch m := writerRe.FindStringSubmatch(sys); {
	case strings.HasPrefix(sys, goalCheckPrefix):
		lines = f.goalCheck()
	case m != nil:
		lines = f.worker(strings.ToLower(m[1]))
	case strings.Contains(sys, "YOU ARE THE MASTER OF A SWARM"):
		lines = f.master(last)
	case tools["builtin__finish_task"]:
		lines = f.worker("long task")
	default:
		lines = textSSE("Done.")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, l := range lines {
		_, _ = fmt.Fprintf(w, "%s\n\n", l)
	}
}

// next is the agent's call number, counted from 0.
func (f *fake) next(agent string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.calls[agent]
	f.calls[agent]++
	return n
}

// worker proposes the solution's files one call at a time, runs the check,
// then finishes.
func (f *fake) worker(agent string) []string {
	n := f.next(agent)
	id := fmt.Sprintf("%s-%d", strings.ReplaceAll(agent, " ", "-"), n)
	switch {
	case n < len(f.edits):
		e := f.edits[n]
		return toolCall(id, "builtin__propose_edit", map[string]any{"path": e.path, "search": e.search, "replace": e.replace})
	case n == len(f.edits):
		return toolCall(id, "builtin__sandbox_exec", map[string]any{"command": check})
	case n <= len(f.edits)+3: // a finish held by the goal check is made again
		return toolCall(id, "builtin__finish_task", map[string]any{"status": "done", "summary": "Applied the reference solution; " + check + " passes."})
	}
	return textSSE("Done.")
}

// goalCheck answers the goal check: met, but for gapsTask's first check.
func (f *fake) goalCheck() []string {
	f.mu.Lock()
	gaps := f.gaps
	f.gaps = false
	f.mu.Unlock()
	if gaps {
		return textSSE("GAPS\n- the change: check that every list the documents describe is answered as [] when empty, never null")
	}
	return textSSE("MET")
}

// master plans one unit, starts it when it is ready, and finishes once it is
// done, failed, or nothing is left running.
func (f *fake) master(last string) []string {
	n := f.next("master")
	id := fmt.Sprintf("m%d", n)
	if n == 0 {
		owns := make([]string, 0, len(f.edits))
		for _, e := range f.edits {
			owns = append(owns, e.path)
		}
		return toolCall(id, "builtin__swarm", map[string]any{"action": "plan", "units": []map[string]any{{
			"id": "u1", "title": "the whole change", "goal": "Make the change the task asks for, in every file it owns.",
			// "writer" and a check object are shapes real models send; the
			// daemon's plan intake must take them (Round 18 three_symptoms).
			"kind": "writer", "owns": owns, "check": map[string]any{"command": check},
		}}})
	}
	f.mu.Lock()
	finished := f.finished
	f.mu.Unlock()
	switch {
	case finished, strings.Contains(last, "finishing: running writers end"):
		return textSSE("Done: the swarm's one unit is merged.")
	case readyRe.MatchString(last):
		return toolCall(id, "builtin__swarm", map[string]any{"action": "spawn_writer", "unit": "u1"})
	case strings.Contains(last, "unit u1: done"), strings.Contains(last, "unit u1: failed"),
		strings.Contains(last, " 0 unit(s) running") && n > 2,
		n > 200: // never loop for ever: the job's timeout would make the trial VOID, not tell us why
		f.mu.Lock()
		f.finished = true
		f.mu.Unlock()
		return toolCall(id, "builtin__swarm", map[string]any{"action": "finish"})
	}
	return toolCall(id, "builtin__swarm", map[string]any{"action": "wait"})
}

func toolCall(id, name string, args map[string]any) []string {
	raw, _ := json.Marshal(args)
	escaped, _ := json.Marshal(string(raw))
	return []string{
		fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}]}}]}`,
			id, name, string(escaped)),
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1000,"completion_tokens":50}}`,
		`data: [DONE]`,
	}
}

func textSSE(text string) []string {
	escaped, _ := json.Marshal(text)
	return []string{
		fmt.Sprintf(`data: {"choices":[{"delta":{"content":%s}}]}`, string(escaped)),
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":10}}`,
		`data: [DONE]`,
	}
}
