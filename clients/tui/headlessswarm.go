package tui

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"mochiii/protocol"
)

// A SWARM FOR SCRIPTS AND CI (S8; docs/SWARM_DESIGN.md, "Headless"):
//
//	mochiii --swarm "add a status field end to end" --allow run,edit --max-usd 3 --output stream-json
//
// The same swarm /swarm runs in the terminal, on an unattended connection
// (daemon/swarmheadless.go):
//
//   - no plan card: --swarm is the yes to the plan and to the swarm grant;
//   - --allow still decides every command, network call and third-party tool:
//     the grant leaves those to the client, which answers from the flags at
//     once (answerFor), and --allow run is needed, since a unit is done only
//     when its check passes in the sandbox;
//   - --max-usd and --max-calls are the swarm's whole budget (calls are model
//     calls, over every worker), not the connection's limits; --timeout hangs
//     up, which stops the swarm (its record stays, for /swarm resume);
//   - --allow edit writes the merged change at the end, as for any run;
//   - the exit code is the swarm's end: 0 when its whole check passed, 5 when
//     it failed or was stopped, 4 when a call needed a flag it was not given.
//
// stream-json carries each status as a {"type":"swarm"} line and each tool
// event's worker as "agent"; text output says each unit's progress on stderr.

// headlessSwarmFlagRefusal says why the flags cannot run a swarm, nil when they
// can or when it is no swarm (parseHeadlessFlags).
func headlessSwarmFlagRefusal(o headlessOptions) error {
	if !o.swarm {
		return nil
	}
	switch {
	case o.task != "":
		return errors.New("--swarm and --task cannot be used together: a swarm is a long run of its own")
	case o.plan:
		return errors.New("--swarm and --plan cannot be used together: the swarm's master plans")
	case o.skill != "":
		return errors.New("--swarm and --skill cannot be used together")
	case len(o.images) > 0:
		return errors.New("--swarm takes no --image: say what the swarm should do in its goal")
	case o.maxTokens > 0:
		return errors.New("a swarm's budget is --max-usd and --max-calls, not --max-tokens")
	case o.save != "":
		return errors.New("--swarm and --save cannot be used together: a swarm keeps its own record (/swarm resume)")
	case !o.allowRun:
		return errors.New("--swarm needs --allow run: a unit is done when its check passes, and checks run in the sandbox")
	}
	return nil
}

// headlessSwarmGoal is the run's goal from --swarm, with -p refused beside it.
func headlessSwarmGoal(promptFlag string, hf headlessFlags) (string, error) {
	if hf.swarm == "" {
		return promptFlag, nil
	}
	if strings.TrimSpace(promptFlag) != "" {
		return "", errors.New("--swarm takes the goal itself: give it instead of -p")
	}
	return hf.swarm, nil
}

// headlessSwarmCaps are a swarm's capabilities: CapSwarm, and none of the
// connection's limits, which a swarm request is refused with -- its limit is
// its budget (headlessSwarmBudget).
func headlessSwarmCaps(o headlessOptions, caps []string) []string {
	if !o.swarm {
		return caps
	}
	caps = slices.DeleteFunc(caps, func(c string) bool {
		for _, limit := range []string{protocol.CapMaxCallsPrefix, protocol.CapTimeoutMSPrefix,
			protocol.CapMaxTokensPrefix, protocol.CapMaxUSDMicrosPrefix} {
			if strings.HasPrefix(c, limit) {
				return true
			}
		}
		return false
	})
	return append(caps, protocol.CapSwarm)
}

// headlessSwarmBudget is the swarm's budget from --max-usd and --max-calls;
// nil leaves the daemon's default.
func headlessSwarmBudget(o headlessOptions) *protocol.TaskBudget {
	if !o.swarm || (o.maxUSD <= 0 && o.maxCalls <= 0) {
		return nil
	}
	return &protocol.TaskBudget{USD: o.maxUSD, Calls: o.maxCalls}
}

// headlessSwarmRefusal says why this daemon cannot run the swarm, "".
func headlessSwarmRefusal(hs protocol.HandshakeResponse, o headlessOptions) string {
	switch {
	case !o.swarm:
		return ""
	case !hasFeature(hs, protocol.FeatureSwarmUnattended):
		return "the running daemon is older than this client and cannot run a swarm unattended " +
			"-- restart it: ./run-tui.sh --stop && ./run-tui.sh"
	case o.piped != "":
		return "--swarm takes nothing piped in: say what the swarm should do in its goal"
	}
	return ""
}

// headlessSwarm follows a swarm's status: the latest for the result, and in
// text output a line on stderr whenever the phase or a unit's state changes.
type headlessSwarm struct {
	last  *protocol.SwarmStatus
	said  map[string]string // unit ID (and "" for the phase) -> what was last said of it
	out   io.Writer
	quiet bool // machine output: nothing on stderr
}

func newHeadlessSwarm(out io.Writer, quiet bool) *headlessSwarm {
	return &headlessSwarm{said: map[string]string{}, out: out, quiet: quiet}
}

// status takes one status.
func (h *headlessSwarm) status(st protocol.SwarmStatus) {
	h.last = &st
	if h.quiet {
		return
	}
	if h.said[""] != st.Phase {
		h.said[""] = st.Phase
		line := "swarm " + st.Phase
		if st.Phase == protocol.SwarmPhaseRunning {
			line += fmt.Sprintf(": %d unit(s), budget %s", len(st.Units), swarmAmountWords(st.Budget))
		}
		if st.Detail != "" {
			line += ": " + st.Detail
		}
		say(h.out, "%s\n", sanitizeText(line))
	}
	for _, u := range st.Units {
		now := u.Status + "/" + u.Child
		if u.Status == "" || h.said[u.ID] == now {
			continue
		}
		h.said[u.ID] = now
		line := fmt.Sprintf("unit %s %s", u.ID, u.Status)
		if u.Child != "" && u.Status == protocol.SwarmUnitRunning {
			line += " (" + u.Child + ")"
		}
		if u.Title != "" {
			line += ": " + u.Title
		}
		say(h.out, "%s\n", sanitizeText(line))
	}
}

// swarmAmountWords is a budget in words: "$2.00, 600 calls".
func swarmAmountWords(a protocol.SwarmAmount) string {
	return fmt.Sprintf("$%.2f, %d calls", a.USD, a.Calls)
}

// headlessSwarmExit is the stop and exit code of a swarm that ended without an
// error: only a swarm whose whole check passed is done (exit 0); a failed or
// stopped one, or one whose end never came, is incomplete (exit 5).
func headlessSwarmExit(stop string, st *protocol.SwarmStatus, swarm bool, code int) (string, int) {
	if !swarm || stop != "done" {
		return stop, code
	}
	switch {
	case st == nil:
		stop = "incomplete:swarm_no_status"
	case st.Phase != protocol.SwarmPhaseDone:
		stop = "incomplete:swarm_" + st.Phase
	}
	return unfinishedExit(stop, nil, code)
}

// agentLine is a tool line in text output, led by its worker's name when a
// swarm's worker made the call.
func agentLine(a protocol.ToolActivity, line string) string {
	if line == "" || a.Agent == "" {
		return line
	}
	return a.Agent + " " + line
}
