# Swarm: one goal, split, worked at once, joined and proven

**Status:** designed 2026-12-22. The owner approved the plan the same day and took the three decisions
below. Later that day an amendment, [Master, readers and the rolling join](#master-readers-and-the-rolling-join),
replaced the one-shot planner, the workers and the join at the end: **where it differs from the sections
before it, the amendment holds.** S1 and S2 are built, each on its own branch; nothing from S3 on is built.
Each milestone at the end of this page is its own pull request, opened only on the owner's word.

`/swarm <goal>` splits one goal into units, works the units **at the same time**, each in its own private
copy of the project, and joins the results into one change that has passed the project's tests. A worker
reads, edits the files its unit owns, runs real commands, starts background programs and reads their logs.
The person reviews one diff at the end, as after a long task.

## Why earlier designs said no, and what changed

[`MULTI_AGENT_DESIGN.md`](MULTI_AGENT_DESIGN.md) §3 rejected "fully concurrent peer agents" because of three
constraints in the code. Each still holds. What changed is that each now has an answer that does not
weaken it:

| Constraint | Still true | The answer here |
|---|---|---|
| **C1.** The approval channel carries one question at a time, over the turn's one connection (`connApprover`, `toolapproval.go`). A client with a question open does not read the connection, so output written meanwhile backs up until the 60-second write deadline ends the turn | yes | **One question open at a time, still.** A broker queues the workers' questions, and only the worker that asked waits. Everything the workers say goes through **one writer**, which holds it while a question is open |
| **C2.** A tool nobody configured asks | yes | the read tools are allowed in the shipped settings (the parallel helpers rely on this), and the swarm grant below answers the rest the way auto-approve does |
| **C3.** Applying edits takes an exclusive per-workspace lock (`LockWorkspaceApply`), so two writers queue | yes | **No worker writes the project.** Each writes its own copy. The project is written once, at the end, through the review that exists today |

Three measured lessons shape the rest:

| What was measured | What it means for a swarm |
|---|---|
| `/team` against a single agent (Round 15, [`TEAM_ROUNDS.md`](TEAM_ROUNDS.md)): 7 of 10 against 8 of 10, at 1.36 times the tokens. Its Coder cannot run a command and asked to 21 times | **a worker runs commands.** A worker that cannot see its own build fail is not doing the job |
| Parallel helpers ([`PARALLEL_HELPERS_DESIGN.md`](PARALLEL_HELPERS_DESIGN.md)): the model used them in 0 of 7 trials | **the split is not the model's option.** The coordinator splits every swarm, and what workers should know is put in front of them rather than offered as a tool to call |
| Automatic shape routing (`MULTI_AGENT_DESIGN.md` §15): falsified twice | **the person chooses.** `/swarm` is a command, and no other turn ever becomes a swarm |

## The owner's decisions (2026-12-22)

1. **The swarm runs on auto-approve's rule.** Starting the swarm is the **swarm grant**.
   - **Scope:** this swarm only: its workers, their copies, and the calls auto-approve would answer by
     itself, those whose verdict (`AutoVerdict`, `protocol/extras.go`) has no `Asks`.
   - **Who answers:** the daemon answers those calls itself. The audit records them as answered by the swarm
     grant.
   - **What still goes to the person:** everything auto-approve asks about, namely credentials, the user's
     accounts and keys (gh, ssh, aws, npm publish, a keyed MCP server), sends other than curl and git push,
     deletes, decoded text given to a shell, anything set to run later, and `MOCHIII.md`.
   - **Lifetime:** in memory only. It ends with the swarm and is never saved. `/swarm resume` gives it again ([Resuming](#resuming)).
   - **The plan card says it in one line:** "Workers run under auto-approve's rule; they stop for
     credentials, accounts and deletes."
2. **When a worker reaches one of those questions, only that worker pauses.** Its question waits in the
   queue, named for the worker, and the other workers keep going. The board says how many questions are
   waiting and whose they are.
3. **The first version has all four extras:** the hypothesis race, the shared notes, new units proposed
   during the run, and steering one worker from the terminal. Each is on inside `/swarm` and has its own
   setting to turn it off. None of them changes anything outside `/swarm`.

## How a swarm runs

**Amended:** a master agent now plans and directs the run, readers stay for the whole swarm, writers start
from the merged work, and each finished writer is merged at once. See
[Master, readers and the rolling join](#master-readers-and-the-rolling-join).

```
/swarm <goal>                      /swarm race <goal> forces competing attempts at one goal
  1 PLAN     a planner reads the project and writes the plan with plan_swarm;
             the daemon checks it; the plan card shows it; starting it is the swarm grant
  2 FORK     one copy of the project (the base); every worker's copy is made from the base
  3 RUN      units whose dependencies are done start, up to the worker limit (4 by default)
             a worker is a long task in its own copy; it is done when its unit's check passes
             after its last edit
  4 JOIN     each finished unit's changes are merged onto the base in a new copy;
             what does not merge, and what workers asked to change in shared files,
             goes to an integrator; then the project's whole check runs, with up to 2 repairs
  5 DELIVER  one diff, through today's review, and a report of every unit
```

### 1. Plan

The planner is one model run with the read tools and one more, `plan_swarm`, which takes the plan:

| Field | Meaning |
|---|---|
| `id`, `title` | a short name (`w1`, `api-status`) and a line for the board |
| `goal` | what the unit must achieve, in the planner's words |
| `kind` | `contract` (shared types, interfaces and settings the others build on), `edit`, `research` (finds and reports, edits nothing), or `race` |
| `owns` | the files and folders this unit may change. No two units own the same path |
| `reads` | files it should read first. A hint, not a limit |
| `deps` | the units that must finish first |
| `check` | the command that proves the unit done, such as `go test ./api/...` |
| `hypotheses` | for a `race` unit only: two or three different explanations, one per attempt |

The daemon checks the plan before anyone sees it. A plan is refused, with every reason, if:

- two units own the same path, or a path is outside the project;
- the dependencies form a cycle, or name a unit that does not exist;
- it has more than 12 units;
- an `edit` or `contract` unit has no check;
- a race has fewer than two hypotheses, or two that say the same thing.

A refused plan goes back to the planner once, with the reasons. If the second plan is refused too, or the
planner writes a plan of one unit, the goal runs as an ordinary long task, and the person is told why. A
goal that does not split is not made to.

**Contracts first.** The planner is told to put what several units depend on (a type, an interface, a
config key, a database column) in a `contract` unit that the others wait for. This is how people split work
between them, and it removes most of the conflicts a join would otherwise meet.

The provider path has no way to force a tool call (there is no `tool_choice` in it), so the plan is read
from the `plan_swarm` call. If the planner answers in text, the text is parsed for the same JSON. If neither
is there, that counts as the refused plan above.

### 2. Fork

- **The base** is one copy of the project, made the way the working copy is made today (`newStagedWorkspace`,
  `stage.go`): the files the index walks, without `.gitignore`d and protected folders, with dependency
  folders linked rather than copied.
- **Every worker's copy is made from the base,** not from the project. So every worker starts from the same
  tree, even while the person goes on editing.
- **Before copying,** the daemon checks free disk space for the base, one copy per worker and one for the
  join. If there is room for fewer, fewer workers run, and the plan card says so.
- **A project too large to copy** (the working copy's own limits) cannot be isolated, so it cannot be a
  swarm, and `/swarm` says so.

### 3. Run

**Each worker** is a long task (`runLongTask`) in its own copy: fresh segments, its own ledger, its own
share of the budget, and its own tools. A worker is done when its unit's check has passed after its last
edit, the long-task finish gate with the unit's check in it; a finish without that run runs the check itself.

**A worker's tools** take 16 places on the menu. A long task's menu holds 24, so 8 are left for the web
tools and the person's own servers.

| Group | Tools |
|---|---|
| Read | `read_file`, `list_directory`, `grep`, `search_code`, `repo_map`, `find_files` |
| Edit | `propose_edit`, `propose_ast_edit`, which refuse a path outside the unit's `owns` |
| Run | `sandbox_exec`; `run_command`, which today is withheld from long tasks because nobody is there to answer and is offered to workers because the grant and the queue now answer; `process` (below) |
| Task | `update_tasks`, `record_finding`, `finish_task`, `checkpoint` |
| Swarm | `swarm`, one tool whose actions are `post_note`, `read_notes`, `request_change` and `propose_unit` |

- **Not offered:** `investigate`, since a worker starts no helpers and no swarm; and `rename_symbol`, whose
  language server reads the real files, not the worker's copy.
- **The integrator** has the read, edit and run tools over the files of what it resolves; the goal review's also cover the files and folders its gaps name.

**A worker that needs a file it does not own** asks with `request_change`: the file, the change and why. The
request goes to the join; one made during the join is made after the step that asked for it. A command that changes a file outside `owns` (a formatter, `go mod tidy`) is not
refused, since the command cannot know. Those changes are carried to the join as requests, with their diff.

**What each worker has of its own:**

| | |
|---|---|
| Files | its copy |
| Context | its own segments and ledger |
| Temporary files | its own `TMPDIR` |
| Network ports | its own `PORT` (a free port the daemon finds), so two test servers do not collide |
| Programs | its own process group, ended with the worker |

**Three lanes keep the workers from fighting over what they share:**

| Lane | What it guards | How |
|---|---|---|
| **Provider** | how many model requests are in flight | starts at the worker limit; **halves** when rate limits (429) start, at most once per 30 seconds; **adds one** after a quiet minute. A model on this computer gets one, as the helpers do. Each request still waits out a rate limit as today (`retry.go`) |
| **Machine** | builds and tests at once | at most `min(4, CPUs ÷ 2)`, and a new one waits while memory is short or the load is high. This laptop: 16 CPUs but about 3 GB of memory free, and 4 test shards was the right number, 8 too many |
| **System** | anything that runs in the real project or changes the computer: package installs, git writes, global package managers | one at a time |

**The budget is one budget for the swarm,** in minutes, dollars, model calls and tokens:

- the planner may spend up to 10% of it;
- the workers share 70%. A unit takes an equal share of what is left when it starts, and what it does not
  spend goes back;
- **at least 20% is held for the join from the start.** Others borrow only what lies above its keep: the goal
  check twice and two integrators at a writer's least. The first run of the pipeline's cost comparison
  (`MULTI_AGENT_DESIGN.md` §14) went incomplete because its early phases drank the whole pool.

### 4. Join

1. **Merge.** A new copy is made from the base, and every unit whose check passed is merged into it with a
   three-way merge (built on `lineHunks`, `stage.go`): the base, the unit's copy, and what is merged so far.
   Contracts go first, then units in the order they finished. Changes that do not overlap merge by
   themselves.
2. **Integrate.** An integrator run gets what did not merge, the `request_change` requests, the changes
   commands made outside `owns`, and all the notes. It resolves them in the integration copy.
3. **Check.** The project's whole check runs: the planner names it, and the integrator may correct it.
4. **Repair.** If the check fails, the integrator gets the failure and the units whose changes touch the
   failing files, and tries again, at most twice.
5. **A unit that never passed its own check is not merged.** Its diff stays in the ledger, the report lists
   it, and `/swarm review` shows it.

### 5. Deliver

- **One diff** goes through today's review.
- **If the whole check passed,** auto-approve applies the diff as it applies any reviewed change.
- **If it failed,** the diff is offered marked failed and **is never applied without the person's yes**,
  auto-approve or not.
- **A report** names each unit's result, what the join merged, resolved and left out, the check, the time
  and tokens against the budget, and each worker's span on a timeline.
- **The speedup** shows on that timeline: the workers' total time divided by the swarm's wall-clock time.

## Who decides what

The coordinator is Go code in the daemon. Models plan, work and integrate. Nothing a model writes widens
what may run.

| Decision | Made by |
|---|---|
| which units exist | the planner proposes; the daemon's checks accept |
| what a worker may change | `owns`, enforced in the edit tools |
| whether a call may run | the daemon's decision chain and auto-approve's rule (`autorule.go`) as today; then the swarm grant; then the person |
| when a unit is done | its check passing after its last edit |
| when the swarm is done | the whole check passing after the join |
| whether a proposed unit joins the plan | the daemon's checks, never a model |
| which race attempt wins | the first whose check passes |
| what is merged | the three-way merge; the integrator only for what it leaves |

**Every check runs as a tool call, through the same rule.** The coordinator never runs a command itself,
so a check a model wrote is judged like any other command.

## Questions, the queue and the one writer

- **Questions.** A call auto-approve would answer is answered by the swarm grant. Any other call becomes a
  question in a queue. Questions go to the person one at a time, each named for its worker. Only the worker
  that asked waits.
- **Answers.** An answer is still bound to the exact question it answers (`verifyApproval`). The queue only
  decides the order.
- **One writer.** Everything the workers say, and every question, is written to the connection under one
  lock (`swarmConn`, `swarmbus.go`). While a question is open, it holds what arrives, keeping each worker's
  latest state and each call's latest step.
  It holds at most 2,000 events, and 250 more for each child the swarm is running, up to 6,000. Past that
  it drops intermediate steps first, and says how many when the question closes.
- **Nothing is lost.** Every worker's full record is in its log file anyway.
- **When the board stays live.** A terminal that reads the connection while its approval panel is open can
  say so in its handshake. The daemon then keeps writing during questions, and the board stays live.
- **Headless.** An unattended run asks no person: a command, network call or other server's tool, and any
  question the grant does not cover, goes to the run, which answers it from `--allow` (S8, HEADLESS.md).
- **"Yes for this turn."** It means this swarm. One map of those answers is shared by the workers, behind a
  lock.

## Logs and programs that keep running

- **Logs.** Every worker writes a log of its steps and its commands' output to
  `~/.local/state/mochiii/swarms/<id>/` (owner-only folder; the last 20 swarms kept), beside the swarm's
  ledger.
- **`process`.** It lets a worker start a program that keeps running (a dev server, a watcher, a test
  database), read its output, and stop it:

| Action | What it does |
|---|---|
| `start` | runs a command in the worker's copy, decided by the same rule as `run_command`; output to a log of at most 8 MB that keeps its newest part |
| `logs` | the last lines, or the lines since a mark, optionally only those matching a pattern |
| `stop` | ends the program and everything it started |
| `list` | the worker's programs, how long each has run, and how each ended |

- **Limits.** At most 3 programs a worker. They all end with the worker. If the daemon dies, the reaper
  that ends sandboxed commands today (`sandboxreaper_linux.go`) is extended to end them too.
- **Nothing can be typed into a program,** which `run_command` already promises, so sudo cannot prompt.
- **System logs** (`journalctl`, files under `/var/log`) are read with `run_command` under the same rule.

## The four extras

### Hypothesis race

- **When.** For a fault with more than one plausible cause, the planner may make a `race` unit, and
  `/swarm race <goal>` makes one.
- **How it runs.** Two or three attempts run at once, each in its own copy, each told one hypothesis.
- **The winner** is **the first whose check passes**. If two pass in the same second, the smaller diff
  wins.
- **The others** are stopped, their programs ended and their copies removed. What they found is kept as
  notes.
- **If none passes,** nothing is merged, and the report gives each attempt's last check.
- **Budget.** The race's share is split between the attempts, and the winner gives back what it did not
  spend.

### Shared notes

- **Posting.** A worker posts with `post_note`: a kind (`contract`, `finding` or `warning`), at most 1 KB of
  text, and the files it concerns. Each note carries its author and time.
- **Limits.** 64 notes a swarm, 8 a worker.
- **Notes are put in front of workers, not left to be asked for.** When a worker's next segment starts, the
  notes that concern its files arrive in its task state. The helpers measurement is why: an optional tool
  goes unused.
- **Notes are untrusted text.** They arrive inside a fence, with any tag-like text in them defused the way
  web pages and retrieved files are (`neutralizeDelimiters`; the fence's tag is registered with the others
  it protects). A worker that read a hostile file can tell the others something, but it cannot instruct
  them, and nothing a note says changes what anyone may run.
- **The integrator** sees every note.

### New units during the run

- **Proposing.** A worker that finds work outside its unit proposes it with `propose_unit`: the goal, the
  files, the dependencies, the check, and why.
- **Accepting.** The daemon's checks accept it only if all of these hold:
  - its files are owned by no unit, or are handed over from the proposer's own;
  - the plan stays at 12 units or fewer;
  - enough budget is left for a unit's share.
- **Never a model.** No model decides whether a proposed unit joins.
- **Outcome.** An accepted unit joins the plan and starts when a worker is free; a refused one comes back
  with the reason.

### Steering

- **`/swarm tell w2 <text>`** gives worker w2 the person's note at the start of its next segment.
- **`/swarm stop w2`** stops one worker. Units that depend on it wait. `/swarm stop all` stops every worker.
- **`/swarm restart w2`** starts w2's unit again in a fresh copy from the base, with what it found kept as
  notes.
- **Transport.** The first connection is busy carrying the swarm, so the terminal sends these on a second
  one. The daemon finds the swarm in its list of running swarms, as it finds running long tasks today.
  The second connection is checked by the same peer check as every connection.

## When things go wrong

| Case | What happens |
|---|---|
| A worker's provider fails after its retries | that unit stops with the provider's reason, and runs once more in a fresh copy if the budget allows |
| A worker crashes | the crash is contained to that worker; its unit fails, and runs once more |
| A worker is stuck (two segments without progress, as a long task) | stopped and reported, not run again by itself; `/swarm restart` runs it again |
| A unit's check never passes within its share | not merged; listed in the report |
| A unit's dependency failed | it does not start; the report says which unit it waited on |
| Every unit failed | the swarm ends failed and nothing is merged; the report gives each reason |
| Rate limits | the provider lane halves; the swarm slows, and finishes later |
| The person presses esc, or closes the terminal | every worker stops; the ledger is saved; nothing is merged; the next launch says so, and `/swarm resume` carries on ([Resuming](#resuming)) |
| The daemon stops or crashes | the ledger saved after every segment loses at most each worker's segment in flight; the next launch says so, and `/swarm resume` carries on ([Resuming](#resuming)) |
| A merge the integrator cannot resolve | that unit's change is left out and reported; the rest is delivered |
| The whole check fails after two repairs | the diff is offered marked failed, and never applied without the person's yes |

**Workers are goroutines in the daemon,** like the helpers, because the queue, the budget and the lanes need
the one connection. The cost of that choice is that a fatal Go runtime error (a map written by two
goroutines, say) cannot be recovered, and would stop every worker at once, not one. So:

- every field of the daemon's `Server` that the agent path writes is audited before workers share it;
- what a turn keeps for itself (its ledger, its proposals, its tool-output budget) is made per worker;
- the tests include ones that detect overlapping writes, not only the race detector, which missed exactly
  that in the helpers work;
- a crash still loses at most the segments in flight, because of the ledger.

## Security

**What does not change:**

- the daemon's decision chain is the only authority on what runs;
- auto-approve's rule is unchanged;
- this product's keys are never in a command's environment;
- reads outside the project follow today's rules;
- an unattended swarm follows the never-list of headless runs ([`HEADLESS.md`](HEADLESS.md)).

**What is new, and how each is held:**

| New | Held by |
|---|---|
| the swarm grant | its scope: one swarm, in memory, only calls auto-approve would answer; audited; never saved |
| notes between workers | untrusted text: fenced and defused; never instructions; never permissions |
| the second connection | the same peer check; it acts only on a swarm running for this workspace |
| programs that keep running | bounded logs; no input; ended with their worker or by the reaper |
| more agents reading more files | each call is judged alone; no worker can widen another's tools or files, and no text can widen any |
| a planner choosing checks | a check is a command like any other, judged by the same rule |

## What the person sees in the terminal

- **`/swarm <goal>`** shows "planning", then the **plan card**: the units with their files, dependencies and
  checks, the budget, and the grant's line.
  - With auto-approve off: **enter** starts the swarm, **e** opens the plan as text to change and send
    again, **esc** drops it.
  - With auto-approve on, the swarm starts at once, and the card stays as its record.
- **The board** is the agent panel (`agentpanel.go`) with one row per worker: its unit, what it is doing
  and for how long, its calls, and its check. Above the rows: the phase, the time, the budget spent, and the
  questions waiting.
- **A question** names its worker: "w3 · api-status asks: it uses an account or key of yours (gh)".
- **Commands:**
  - `/swarm log w2` shows a worker's steps and its commands' output;
  - `/swarm tell`, `/swarm stop` and `/swarm restart` steer;
  - `/swarm resume` and `/swarm review` work as they do for long tasks;
  - `/swarm budget` sets the budget, as `/task budget` does.
- **The end card** has each unit's result, the join, the whole check, the spend, and the timeline. Then
  comes the review.
- **Headless:** `mochiii --swarm "<goal>"` runs the same swarm with no terminal. `--output stream-json`
  gives every event with its worker's name, so a scheduled job can run a swarm.

## Settings

In `models.json`, beside the long-task settings:

```json
{ "mcp": {
    "swarm":  { "max_workers": 4, "race": true, "notes": true, "replan": true, "steering": true },
    "budget": { "swarm": { "minutes": 45, "usd": 2.00, "calls": 600 } } } }
```

- **`max_workers`:** 4 by default, at most 8.
- **The four switches** turn each extra off.
- **The budget's numbers** are a start: about four long tasks' calls in one and a half long tasks' time,
  since the work runs at once. Round 18 says whether they are right.
- **A model on this computer** gets one worker at a time, as it gets one helper.

## Not included

- **VS Code.** The extension stays as it is until the owner says otherwise. The new protocol fields are ones
  it ignores.
- **A swarm that starts by itself.** No turn becomes a swarm without `/swarm`.
- **A model deciding** what may run, whether a unit joins the plan, or whether the work is done.
- **Typing into a running program**, or any program that needs a person at a prompt.
- **Workers that start helpers or swarms.** Depth stays one.
- **A worker editing outside its files.** It asks instead.
- **Other computers or containers per worker.** Commands run as they run today.
- **A model per role.** That is roadmap item C4, designed in `TEAM_ROUNDS.md` with its own rules. If it is
  built, a swarm could use it, after its own measurement.

## Master, readers and the rolling join

**An amendment, 2026-12-22.** After the plan above was approved, the owner asked another session to make
the swarm sturdier in how it is run and in how it shares the machine. That session's plan, approved by the
owner there the same day, is this section. The two sessions agreed how it sits on S1 and S2, which are built
as described below. **Where this section and the sections above differ, this section holds:**

| Above | Now |
|---|---|
| a planner writes the plan once, and Go code runs it | a **master** agent plans and directs the whole run through one tool, and the daemon checks every step it takes |
| one kind of worker | **writers**, one unit each, ended as soon as it is done; and **readers**, read-only, kept for the whole swarm |
| every worker's copy is made from the base | a writer's copy is made from the **integration copy**, so it starts with the merged work of the units it depends on |
| the join runs once, after every unit | each passing writer is **merged as it finishes** (the rolling join), and there is still one review, at the end |
| planner 10%, workers 70%, join 20% | master 10%, readers 15%, writers 55%, join 20% |

Every safety promise above still holds. The daemon decides what runs. Auto-approve's rule and the swarm
grant are unchanged. Nothing a model writes widens what any agent may do.

### The shape

```
supervisor (Go, in the daemon)   every child's life, budget, lanes, lease and copy; checks every master action
 └─ master (model)               plans, starts children, asks, waits, tells, stops, reruns, finishes;
    │                            it reads, but it cannot edit or run a command
    ├─ readers (model, up to 3)  read-only, for the whole swarm: map an area, answer, review diffs there
    ├─ writers (model, up to 4)  one unit each: a long task in its own copy, reclaimed the moment it ends
    └─ integrator (model)        started for a conflict, or for a check that fails after a merge
integration copy                 each passing writer is merged into it at once; new writers are forked from it
```

The names on the board, on questions and in events (S1's `Agent` field) are `master`, `r1` to `r3`, `w1`
onwards and `i1` onwards.

### The supervisor

- **A table of children.** For each child: its kind, its state (started, running, then done, failed or
  cancelled, then reclaimed), its lease, its budget share, its copy, its process group, its `PORT` and its
  `TMPDIR`.
- **Every master action is checked before it runs.** It is refused, with the reason, if:
  - a unit's `owns` overlaps that of a running or merged unit;
  - the plan would pass 12 units, or its dependencies would form a cycle;
  - the lanes have no room for it;
  - the budget left is below what a unit needs: the median calls of the units that finished, times the
    cost of a call, with a floor.
- **Leases.** A child renews its lease with every model call and every tool call.
  - **Expiry:** 3 minutes without progress, or a long task's stuck rule, stops the child, and the master
    hears that it is stuck.
  - **Waiting is not lack of progress.** Time in a lane, in a provider's backoff, or with a question in the
    queue does not count. The daemon learns of those waits from S2's wait observer (below).
- **Reclaimed exactly once,** however a child ends:
  - its programs are ended;
  - its copy and its `TMPDIR` are removed;
  - its `PORT` is freed;
  - its unspent budget is returned;
  - its log is closed.

  After a daemon that died mid-swarm, the startup sweep removes the copies (S2 names them so that it does),
  and the reaper ends the programs.
- **Contained failures.** Each child has its own `recover`. The children's contexts form one tree: esc or a
  stop ends the swarm's context, and every child with it.
- **The master is not a single point of failure.** If its provider fails after its retries, or its budget
  is spent, the supervisor runs the rest of the plan by itself in dependency order (**autopilot**), then
  joins and delivers. It says so: "master unavailable, finishing the plan".
- **The ledger** records every master action and every change of a child's state as it happens. So
  `/swarm resume` brings back the master, the readers and the unfinished units ([Resuming](#resuming)).

### The master

The master has the read tools and **one more, `swarm`.** It has no edit tool and no command tool, and
`resolveExecutable` refuses them to it. So it delegates because it cannot do otherwise (the helpers lesson:
an optional tool goes unused).

| Action | What it does |
|---|---|
| `plan` | the first units, with the `plan_swarm` fields of §1, checked as there |
| `spawn_writer` | one unit: its goal, `owns`, `reads`, `deps`, check and budget share |
| `spawn_reader` | an area, and what to look for in it |
| `ask` | a question for a reader; the answer is at most 2 KB |
| `wait` | waits for the next batch of events: a unit done, failed or stuck, a reader's finding, a proposed unit, a merge conflict, a budget mark |
| `tell` | a note for a running writer, given to it at its next segment |
| `cancel`, `retry` | stops a unit; runs it again in a fresh copy, with a hint |
| `finish` | ends the swarm and starts the final whole check |

- **What it sees.**
  - Events come as short digests: at most 1 KB each, never a tool's raw output.
  - Each `wait` ends with a line of budget and lanes.
  - Its context is folded as any long context is (`fold.go`).
  - Its system prefix stays the same across calls, so the provider's cache keeps working.
- **It ends** on `finish`, when its budget is spent, or on esc. When every unit has ended and nothing is
  waiting, the supervisor finishes for it.

### Readers

- **Read tools only,** the helpers' list. **They never ask the person,** as the parallel helpers never do:
  their approver refuses whatever would ask.
- **What they do until the swarm ends:**
  1. **Map.** Each maps its area into a brief of at most 1.5 KB. The brief goes into the first segment of
     every writer whose `owns` or `reads` touch the area.
  2. **Answer.** They answer the master's `ask`, and a writer's question through the `swarm` tool's
     `ask_reader`.
  3. **Review.** When a writer in their area finishes, they review its diff against their map. A warning
     goes to the master as a note: fenced and defused, as all notes are.
- **Kept cheap:**
  - an idle reader makes no model call;
  - answers are kept, keyed by the question and the area's version (a merge into the area moves the
    version on);
  - a reader's context is folded past a threshold;
  - readers share 15% of the budget; once it is spent, a reader answers from what it kept, or says so;
  - under rate limits, readers' reviews are the first thing to wait.
- **They end** with the swarm, or when the master dismisses one.

### Writers

- **A writer is a unit of §3:** a long task in its own copy, done when its check passes after its last edit.
- **Its copy is forked from the integration copy when it starts,** so the unit sees the merged work of the
  units it depends on.
- **When it ends,** however it ends:
  1. its diff goes into the ledger;
  2. if it passed, it goes to the join;
  3. it is reclaimed at once.

  The master gets a short report: the result, the files, the check, and findings of at most 1 KB.

### The rolling join

- **Each passing writer is merged into the integration copy as it finishes,** with the three-way merge on
  `lineHunks` (`stage.go`).
- **The merge's ancestor is what the integration copy held for the writer's own files when the writer was
  forked.** The supervisor keeps those files' bytes when it starts the writer. The base cannot be the
  ancestor, because a writer no longer starts from it.
- **Right after each merge,** two checks run on the integration copy:
  - the unit's own check;
  - the checks of the merged units that touch the same files.

  So a unit that passes alone but breaks another is found while its writer's work is fresh, not at the end.
- **A conflict, or a check that fails after a merge,** starts an integrator over the integration copy, with
  every file. The master is told.
- **`/swarm diff`** shows the integration copy's diff at any time.
- **Delivery is unchanged:** the whole check, with up to two repairs, then one review. Auto-approve applies
  the diff only if the whole check passed. A failed diff is never applied without the person's yes.

### Sharing the machine

- **The budget is one tree:**

| Share | Of the budget |
|---|---|
| master | 10% |
| readers | 15% |
| writers | 55%: a unit takes its share when it is admitted, and returns what it did not spend when it is reclaimed |
| the join | 20%, held from the start; nothing else can reach it |

  At 80% spent the master is told to finish. At 100% the supervisor finishes on autopilot.
- **Who goes first when a lane is full:**
  1. the join and the integrator;
  2. writers on the critical path, the longest chain of units still to run;
  3. other writers;
  4. readers' reviews.

  A call that has waited a minute moves up one place, but never above the other writers. So a review is
  not starved, and nothing overtakes the critical path or the join.
- **No child starts** while free memory or free disk is below its mark. The disk check counts the
  integration copy and one copy per running writer.

### What S1 and S2 give it

Built, and agreed between the two sessions so that S3 onward does not change these places again.

| Piece | What it does |
|---|---|
| the queue and the one writer (S1) | questions one at a time, only the asker waits; events held while a question is open, at most 2,000 plus 250 for each live child (`setLive`), up to 6,000 |
| the provider lane (S2, `swarmlanes.go`) | its width is the most model callers the swarm can have at once: the master, the readers and the writers. A model on this computer gets one. It **halves** on a rate limit, at most once in 30 seconds. It **drops to one** after 3 calls give up on the provider within 2 minutes (the breaker; a refusal or a bad request does not count). It **grows by one** after each quiet minute |
| the machine lane (S2) | builds, tests and `sandbox_exec` calls, `min(4, CPUs ÷ 2)` at once. Then a command waits up to a minute while less than 1 GB of memory is free or the load is over 1.5 per CPU. The join's commands do not wait on a busy machine |
| the system lane (S2) | one command at a time in the real project: installs, git writes |
| priority (S2) | the four places above, set per child (`withLanePriority`), with the one-minute move up |
| the wait observer (S2) | tells the supervisor when a child waits and for what: `lane-provider`, `lane-machine`, `lane-system`, `provider-backoff`. S3 adds `question` for the queue. Leases leave these waits out |
| lane events (S2) | `cut`, `raise` and `trip`, written to the daemon log and passed to the supervisor, which tells the master |
| forks (S2, `stagefork.go`) | `forkFrom` copies the base or the integration copy, with the record of what that copy changed, so merged work reaches the review. It refuses a copy that would leave less than 1 GB of disk free, and leaves nothing behind when it fails |
| ownership (S2, `swarmisolation.go`) | an edit outside `owns` is refused (`not_owned`), and the refusal points to `request_change` |
| a child's own environment (S2) | `TMPDIR`, `TMP`, `TEMP` and `PORT` for its commands. Inside `sandbox_exec`, which has a private `/tmp`, only `PORT`. Given back exactly once |

### Approvals for the new tools

- **`swarm`** is allowed without asking, for the master and the writers. What it does is checked by the
  supervisor, not by a question.
- **`process`:** `start` is decided by `run_command`'s rule; `logs`, `list` and `stop` are allowed. S3 and
  S4 add both tools to auto-approve's tables. The rule itself does not change.
- **Readers** never ask: their approver refuses anything that would.

### What it changes in the milestones and in Round 18

- **Milestones.** The table below has the amended S3 to S5 and a new S4b. S1 and S2 are as built. S6 to S9
  are as before, except that the board is a tree: the master, the readers and the writers, each with its
  state and the age of its lease.
- **Round 18** gains one arm, reported and not ruled on (below).

## Milestones

One pull request each, in this order, each with tests that fail when its guards are removed and `make check`
green. Nothing in one milestone is turned on by a later one without its own test.

| # | Milestone | It is shown to work when |
|---|---|---|
| S0 | This page, and its rows in the roadmap and the docs index | the owner approves it |
| S1 | **Questions and output:** the queue, the one writer, the swarm grant, and the worker's name on activity and on questions | eight goroutines asking at once each get their own answer, with no wrong denials; a question held open for two minutes while three workers write does not end the turn; the grant answers only what auto-approve would |
| S2 | **Copies and lanes:** the base and its copies, `owns` in the edit tools, a worker's own `TMPDIR` and `PORT`, the three lanes | workers write their copies at once without touching each other; an edit outside `owns` is refused; two installs never overlap; a burst of 429s halves the provider lane |
| S3 | **The supervisor and the master** (amended): the table of children, leases, the exactly-once reclaim, the budget tree and admission, the `swarm` tool and its checks (each kind of bad plan refused with its reason, a one-unit plan run as a long task), autopilot, the ledger | the master's `propose_edit` or `run_command` is refused by `resolveExecutable`; a lease that sees no progress reports the child stuck, and lane, backoff and question waits never do; a master whose provider dies is replaced by autopilot, which delivers; after every test no copy, program, port, `TMPDIR` or goroutine is left, and the budget returned adds up to the whole |
| S4 | **The writers** (amended): a long task per unit forked from the integration copy, `run_command` in writers, `process`, one rerun, the report to the master, the ledger and resume | with a scripted model, writers are seen overlapping in time; a unit sees the merged code of the unit it depends on; a writer killed mid-call fails alone, is reclaimed and runs again; a swarm stopped by SIGTERM finishes after `/swarm resume`, with its master, readers and unfinished units back |
| S4b | **The readers** (new): the map and its brief, `ask` and `ask_reader` with kept answers, the review of finished diffs, the first to wait under rate limits | a brief reaches the first segment of each writer in its area; a repeated question is answered without a model call; in a burst of 429s readers' reviews wait first; a hostile answer or note cannot instruct anyone |
| S5 | **The rolling join** (amended): the three-way merge as each writer finishes, the checks after each merge, the integrator, `/swarm diff`, the whole check, the repairs, the one review | a planted conflict goes to the integrator; two units that each pass but break together are caught at the merge, not at the end |
| S6 | **The terminal:** `/swarm`, the plan card, the board (a tree of the master, the readers and the writers), named questions, `log`, `resume`, `review`, the end card | a live run in a throwaway home folder, never the person's real one |
| S7 | **The extras:** race, notes, new units, steering | each with its own tests: an attempt that passes second is stopped; a note reaches the next segment of the worker it concerns, fenced; a proposed unit is accepted and an overlapping one refused; `tell`, `stop` and `restart` act on one worker only |
| S8 | **Headless and jobs:** `--swarm`, events with the worker's name, the unattended rules | the headless harness, with a question the grant does not cover refused |
| S9 | **Round 18**, below | its rules |

`slash.go` and `inline.go` keep their line counts, as earlier pull requests learned they must for the
retrieval eval. Additions to `REFERENCE.md` go at its end.

## Round 18: what the README may say (rules written 2026-12-22, before any code)

**The question.** On a task wide enough to split, does a swarm finish as often as one long task, and
sooner?

**Before any model is called,** the whole round runs against a scripted model on this computer with a
dummy key. That costs nothing and proves the harness.

**Tasks.**
- The four wide tasks of the helpers comparison, on `daemon/testdata/wide-base`: `wide_status_on_hold`,
  `wide_three_symptoms`, `wide_webhook_contract` and `wide_one_retry_rule`.
- Two new ones written before the run that split cleanly by design: four independent endpoints with their
  tests, and one rule repaired in four packages.
- Hidden tests decide each trial.

**Arms.**
- **L:** one long task in the task's mode.
- **W:** `/swarm` with the settings above.
- **W0:** `/swarm` with the four extras off. It is run only if requests remain after L and W, and it is
  reported, not ruled on.
- **WA:** `/swarm` on autopilot only, the master left out. Added with the amendment, before any code. It is
  run only if requests remain after W0, and it is reported, not ruled on.

**Model.** The provider and model in daily use at the time of the run, named in the record before it starts.
If it reports no cost, tokens per solved task stand in for dollars.

**Trials.** Two a task an arm, the arms taking turns first.

**Protocol.** The protocol of Rounds 15 to 17: probes before trials, the stall rule, at most three tries for
a trial the provider ended, and the same VOID rules.

**The rule.** The README may say `/swarm` finishes wide tasks sooner only if all four hold:

- W solves at least as many trials as L;
- W's median wall-clock time is at most 0.6 times L's;
- W's tokens per solved task are at most 1.5 times L's;
- in at least half of W's trials, two or more workers ran at the same time.

If W solves at least two fewer, the README says so, and every task W lost is diagnosed from its ledger.
Otherwise the result is "no measured difference". Either way, `/swarm` stays what it is: a command the
person chooses.

**Asked first.** The run waits for the owner's yes. Its request ceiling is agreed then, because the owner's
key pays.

### Amendment: Round 18 runs on GitHub Actions (2026-12-25, before any trial)

The owner's laptop cannot host a round of this length, so the round runs on GitHub's own machines. The
question, the tasks, the arms, the trials and the rule above are unchanged, except where this says so.

**Words.**
- A **trial** is one attempt at one task by one arm: a pass or a fail, a time and a token count.
- A **job** is one fresh GitHub machine that runs one trial and is then thrown away. A job may run 6 hours.
- A **run** is one start of the workflow by hand. It runs many jobs, two at a time.

**Runs.** `.github/workflows/round18.yml` starts only by hand (`workflow_dispatch`), by someone who can
write to the repository. It never starts on a push or a pull request, so no fork can reach the key. One run
of a round goes at a time.

| Run | What | Jobs |
|---|---|---|
| 0 | every task, L and W, against the scripted model: no key, no cost | 12 |
| 1 | trial 1 of every task, L and W | 12 |
| 2 | trial 2 of every task, L and W | 12 |
| 3 | W0, both trials, if requests remain | 12 |
| verdict | reads every run's records and applies the rule | 1 |

**WA is not run.** This build has no setting that leaves the master out, and adding one now would change
the thing under test. WA is reported as not run.

**One job is one trial.**
- It builds Mochiii at the commit named for the round. Runs 1 to 3 must name the full commit, the same one
  each time. The verdict refuses records from two commits or two models.
- It builds a clean copy of the task's project, then warms the sandbox's build cache before the clock starts.
- **Both arms go through the real command line,** so their only difference is the arm:
  - L: `mochiii -p "<task>" --task <mode> --allow edit,run --max-calls <n> --output json`, in the task's
    mode. For this, headless `--task` gains `task`, the mode `/task` uses in the chat.
  - W: `mochiii --swarm "<task>" --allow edit,run --max-usd <u> --max-calls <n> --output stream-json`.
- Hidden tests decide the trial, in the sandbox, as before.
- The record holds:
  - pass or fail, and the reason;
  - the wall-clock time of the `mochiii` command;
  - the tokens and cost it reports;
  - for W, the most workers running at once, read from its swarm events.
- The record is kept as the job's artifact, with the trial's logs and ledger, from which a lost task is
  diagnosed.

**Time, VOID and tries.**
- The `mochiii` command may run 100 minutes. Past that it is stopped and the trial is a **fail**, not a VOID:
  slowness is what the round measures, and a VOID would hide it.
- A trial is **VOID** when the sandbox cannot run, the provider fails the probe rule, the starting project
  does not build, or the provider or the daemon ends the run (`incomplete:provider_error`, `error:...`), as in
  Rounds 15 to 17.
- A VOID fails its job, so GitHub's "re-run failed jobs" runs it again. A trial gets **three tries** in all;
  a job killed before it wrote a record still counts as a try. Any run started again skips every trial
  that already has a record.

**The ledger.** The names of the artifacts are the round's ledger, so a run reads what is done without
downloading anything (`scripts/round18/round18.py`). Before a trial calls any model, its job leaves a claim:
the trial may spend up to `--max-calls` requests. After the trial it leaves the record, named pass, fail or
void.

**Pairs.** Each task's L and W trials run side by side, two jobs at a time, so both meet the provider in the
same state. Which arm is listed first alternates task by task, and trial 2 turns the order round.

**Run 0** uses a scripted model on the job's own machine. It replays each task's reference solution, with no
key and at no cost. Every task in both arms must pass. That proves the harness on the same machines the real
runs use. Only then does Run 1 wait for the owner's yes.

**The key and the ceiling.**
- The key lives only in the repository secret `MOCHIII_ROUND18_KEY`, which the owner sets. Runs 1 to 3 read
  it, and Run 0 does not.
- The round's request ceiling is agreed with the owner before Run 1 and set as the repository variable
  `ROUND18_CEILING`. A real run refuses to start unless every claim so far, plus each trial it plans at its
  full `--max-calls`, fits under the ceiling.
- A re-run of failed jobs was not in that sum, so each one checks again before it calls a model, leaving room
  for one other job starting at the same moment.
- The sum counts every try at its full `--max-calls`, so requests actually spent are at most the ceiling.

**The verdict.** `scripts/round18/verdict.py` reads every run's records and applies the rule above:
- L and W are compared on the trials both arms have a record for, so a trial one arm lost to VOIDs counts
  against neither.
- The median time is over all of an arm's trials, solved or not.
- Tokens per solved task are every token of the arm's trials divided by its solved trials.
- W0 is reported, not ruled on.

## Amendment: the guard (2026-12-26)

The owner asked for the master to keep its workers from goal drift, crashes and outside prompt injection,
measured against "AI agent goal drift" (moring.ai). That article's points: drift looks like activity; check
from outside the agent; restart from the original task and a checked state rather than telling the agent to
get back on track; a change of goal is a person's decision; screen shared history before the next agent reads
it. daemon/swarmguard.go implements them.

- **Checkpoints.** At every writer segment's start (each segment already begins from the unit's own goal),
  the daemon reads first-hand counts:
  - edits ownership refused outside the unit's files;
  - segments of edits while the unit's check was not run or failed with the same output (timings and long
    numbers left out);
  - calls spent with the check never passing;
  - the handoff's `GOAL:` line, which swarm writers are asked to open with (weak: the model's own words);
  - instruction-like text in the handoff.
- **Levels.**
  - Watch: any signal, shown on the board.
  - Warn: a strong signal at its own point (3 refused edits, 3 stalled segments, a hostile handoff), or a
    strong signal with any other. The master is told, and every `wait` repeats it until the master answers
    with `tell`, `retry`, `cancel` or `keep`.
  - Stop: 6 refused edits, 5 stalled segments, or a warning still standing two checkpoints later. The daemon
    stops the writer from outside, and `keep` never lifts these limits.
- **After a stop.** The unit fails, its diff stays saved, and a retry runs in a fresh copy. It starts from the
  integration copy, the unit's goal and the guard's note of what went wrong, never the drifted handoff. With
  no master, the autopilot retries such a unit once.
- **Screening.** Instruction-like text (orders to ignore earlier instructions, new roles, role tags, claimed
  authority, secrecy, fetch-and-run, sending secrets, turning a safeguard off) is screened where one agent's
  words reach another:
  - a note is refused, not stored;
  - a reader's map is withheld;
  - a reader's answer is flagged and not cached;
  - a writer's summary and a reader's review are labelled;
  - every event detail the master reads is defused;
  - the master's own `tell`, plan, retry hint and reader focus are refused.

  A shape the person's goal itself contains is exempt. The screening is a tripwire, not a wall: what a model
  writes still widens nothing that runs.
- **The master.** Every `wait` ends with the person's goal, and its directive says workers' words are data.
- **Units added during the run.**
  - At most 4 per run.
  - Unattended: refused, so a headless run never waits on a person.
  - With auto-approve on: a card the person answers.
  - With auto-approve off: the client answers it, and the review lists the unit, with who proposed it and why
    (the owner's choice, 2026-12-26).

## Resuming

Owner's decision, 2026-12-30: **one resume is enough**, not a yes for each agent. Built the same day
(`daemon/swarmresume.go`).

A swarm that was cut off is named at the next launch, once, for seven days:

```text
↻ Your swarm "add user accounts" was interrupted 5m ago when Mochiii stopped · 1 of 3 units done
  /swarm resume carries on · /swarm review shows where it stood
```

**Typing `/swarm resume` is the yes** for the rest of the plan. It gives the swarm grant again, before any
worker starts, and one line says what it covers:

```text
▸ swarm — resuming: 1 done (kept) · 2 to do: the API, the tests · $0.31 of $0.50 left. Workers run under
  auto-approve's rule; they stop for credentials, accounts and deletes.
```

Before this, the plan was already in the ledger, so no plan card came, nothing gave the grant, and in manual
mode every edit and command of every worker was asked about.

- **Why that is a yes to this plan.** Units enter a ledger only after the person's yes to them. A swarm cut off
  before its plan was approved has none: it gets no grant, and its plan card comes as in a new swarm.
- **No wider than the plan card's yes.** Credentials, accounts, sends, deletes and any new plan still ask. The
  whole diff is still reviewed at the end.
- **Nothing about permission is saved.** The ledger says what was planned, never that it may run.
- **What is kept and what is run again.** Done units stay done and their merged work is built on. A unit that
  was being worked on starts again in a fresh copy, and that try is not counted against it. Money and calls
  already spent stay spent.
- **One run of a swarm at a time.** Resuming a swarm that is running in another terminal is refused. One whose
  terminal was just killed is waited for, for up to ten seconds.
