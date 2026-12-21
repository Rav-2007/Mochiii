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

Rules written 2026-12-19, before any run.

- **Tasks:** 4 wide tasks on one project of 48 files (`daemon/testdata/wide-base`), each needing
  facts from its server, its client library and its background jobs. The earlier eval tasks are too
  small to need helpers. Hidden tests decide whether a trial passed.

  | Task | Run as | What it asks |
  |---|---|---|
  | `wide_status_on_hold` | long task | add an order status everywhere statuses are dealt with |
  | `wide_three_symptoms` | `/debug` | three reported problems, one cause in each part |
  | `wide_webhook_contract` | `/fix` | three parts that each break one written contract differently |
  | `wide_one_retry_rule` | `/refactor` | three drifted copies of one rule become one package |

- **Arms:** off (`TASK_EVAL_HELPERS=1`) and 3 helpers (`TASK_EVAL_HELPERS=3`). Same model, 2 trials
  per task, 16 trials, one at a time: off first in trial 1, helpers first in trial 2.
- **Model:** `nvidia/nemotron-3-ultra-550b-a55b` on NVIDIA's free endpoint, the model in daily use.
  It reports no cost, so **tokens per solved task** stand in for cost per solved task.
- **A trial the provider ended** is run again, 3 tries in all, and reported. Any other trial counts.
- **On by default only if all of these hold:**
  - it solves at least as many trials;
  - the median time is at least 20% lower;
  - tokens per solved task are at most 1.25 times;
  - helpers ran at the same time in at least half its trials.
- **Otherwise it stays off.** 16 trials can show a large difference, not a small one, and the
  record will say so. Time spent waiting for a rate limit is in the time, and is reported beside it.

### Amendment during the run (2026-12-19, 10:50)

From about 09:20 the provider stalled and refused requests (429). Three trials it ended part-way were
counted as failures, against the rule above, because a long task keeps its work and reports no
error. They are void and run again. From here on:

- a task the provider ended is a trial the provider ended, whatever it had done;
- a trial starts only after 3 small requests in a row are answered within 10 seconds each;
- **a side check, which does not decide the default:** the model had not used helpers in any trial
  so far, so `wide_three_symptoms` and `wide_webhook_contract` also run once in each arm with one
  sentence added, the same for both, asking for three questions to `investigate` first. It shows
  what helpers do when they are used.

## Result (2026-12-21): helpers stay off by default

13 of the 16 trials ran (2026-12-19 and 20). The last 3 waited a day for the provider to answer
steadily, and the run was stopped there. They could not change the outcome: the last rule needs
helpers to run at once in at least 4 of the 8 helpers trials, and they had run in none of 7.

| | Off | 3 helpers allowed |
|---|---|---|
| Trials | 6 | 7 |
| Solved | 2 | 2 |
| Median time | 461 s | 383 s |
| Median time, rate-limit waits taken out | 372 s | 231 s |
| Tokens per solved task | 2.39 M | 1.82 M |
| Trials where helpers ran at once | — | **0** |

Against the rules: solves as many (2 and 2), time 17% lower (the rule asks for 20%), tokens per
solved 0.76 times (passes), helpers ran at once in 0 of 7 (fails). **It stays off.** No helper ran
in any of these trials, so the differences in time and tokens are not the helpers' doing: the two
arms ran the same code path.

**The side check** (one sentence asking for three questions to `investigate` first): with helpers
allowed, they ran at once in both trials, 12 helpers in all. Each arm solved 1 of its 2. The median
time with helpers was 840 s against 1211 s, and 224 s against 596 s with rate-limit waits taken out.
Two trials an arm decide nothing, but they show the feature works when it is used.

**What this means.** The model does not choose helpers by itself. Before helpers can be on by
default, the model has to be led to use them, and a new comparison has to show that this leading
does not cost solved tasks.
