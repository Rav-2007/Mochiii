# Parallel read-only helpers for long tasks

**Status:** approved 2026-12-19. Built, and **off by default** until the comparison below has run.

A long task (`/fix`, `/debug`, `/refactor`, `/hunt`) can ask `investigate` up to 3 questions in
one call. Each is answered by its own read-only helper, at the same time. The main agent
combines the answers and makes every edit itself.

Not included: helpers that edit or run commands, ordinary questions, `/team`, and helpers that
start helpers. [`MULTI_AGENT_DESIGN.md`](MULTI_AGENT_DESIGN.md) says why edits stay in one place.

## The setting

`mcp.budget.task.parallel_helpers`:

- **Missing, 0 or 1:** off. The tool the model sees is the one it always was, to the byte.
- **2 or 3:** on. A higher number is reduced to 3, with a warning.
- **A model on this machine** always answers one question at a time, since helpers would share
  one processor.

## A helper never asks the user anything

The consent channel carries one question at a time, and a client with a question open does not
read the connection. A second helper's output written meanwhile would back up until the write
deadline ended the turn. So the approval code is unchanged, and helpers cannot reach it:

- They have `read_file`, `list_directory`, `search_code`, `grep` and `repo_map`, which the shipped
  settings allow without asking.
- They do not have `git_history` or `query_compiler_references`. Those start a program, so they ask.
- They run with no approver. A read outside the project is refused; the main agent can still ask
  for it.
- If the user's settings make one of the five tools ask, the questions are answered one after
  another by the ordinary investigator, which can ask.

## Limits and failures

| Case | What happens |
|---|---|
| Model calls | The run's remaining calls are divided before the helpers start: at most 8 look-ups each, plus the call that writes the answer. With fewer than 2 look-ups each, the questions are answered one after another. |
| Money and time | Checked before every helper call. The dollar limit can be passed by the calls already in flight, at most one per helper. |
| One helper fails | The other answers are kept, and its question says why it was not answered. |
| Every helper fails | The call is an error. |
| The user stops, or the daemon does | Every helper stops, and the task waits for them before it saves. |
| A helper crashes | Contained in that helper. |
| Rate limit | Each helper waits and retries as any call does. Three at once reach a free tier's limit sooner. |

Everything the helpers share, the client's connection and the run's budget, is behind one lock
(`helperFanout` in `daemon/investigateparallel.go`).

## The comparison that decides the default

The rules are written before any run, and the run needs the owner's yes to its cost.

- **Tasks:** 4 wide tasks, each needing facts from 3 separate parts of a project. The existing eval
  tasks are too small to need helpers.
- **Arms:** off, and 3 helpers. Same model, 2 trials per task, 16 trials.
- **Cost:** at most about $8, from the $0.50 limit on each trial, plus a small overshoot.
- **On by default only if all of these hold:**
  - it solves at least as many trials;
  - the median time is at least 20% lower;
  - cost per solved task is at most 1.25 times;
  - the model ran helpers at the same time in at least half its trials.
- **Otherwise it stays off.** 16 trials can show a large difference, not a small one, and the
  record will say so.
