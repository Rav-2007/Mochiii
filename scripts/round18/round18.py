#!/usr/bin/env python3
"""Round 18's bookkeeping on GitHub Actions (docs/SWARM_DESIGN.md, "Amendment:
Round 18 runs on GitHub Actions").

Every job leaves artifacts whose NAMES are the round's ledger, so a later run, or
a re-run of failed jobs, knows what is done without downloading anything:

    r18.<label>.<model>.<task>.<arm>.t<trial>.<run id>-<attempt>.claim-m<calls>
        uploaded before the trial calls a model: it may spend <calls> requests
    r18.<label>.<model>.<task>.<arm>.t<trial>.<run id>-<attempt>.<pass|fail|void>
        the trial's record

  round18.py names              every artifact name of this workflow's runs (gh)
  round18.py plan  ...          the run's matrix, or a refusal (exit 1)
  round18.py gate  ...          one job: "run", or "skip: <why>"; a refusal exits 1

A claim counts as a try whether or not its record arrived, so a job killed
mid-trial is still counted, and still charged against the ceiling.
"""
import argparse
import json
import os
import re
import subprocess
import sys

TASKS = [
    "wide_status_on_hold",
    "wide_three_symptoms",
    "wide_webhook_contract",
    "wide_one_retry_rule",
    "wide_four_endpoints",
    "wide_rule_four_packages",
]
TRIES = 3
NAME = re.compile(
    r"^r18\.(?P<label>[a-z0-9-]+)\.(?P<model>scripted|real)\.(?P<task>[a-z0-9_]+)\.(?P<arm>L|W|W0)"
    r"\.t(?P<trial>\d+)\.(?P<attempt>\d+-\d+)\.(?P<kind>claim-m(?P<calls>\d+)|pass|fail|void)$"
)


def parse(names):
    out = []
    for n in names:
        m = NAME.match(n.strip())
        if m:
            d = m.groupdict()
            d["trial"] = int(d["trial"])
            d["calls"] = int(d["calls"]) if d["calls"] else 0
            out.append(d)
    return out


def trials_of(run):
    """The trials a run holds, in the order the jobs start: each task's two arms
    side by side, the arm that goes first taking turns task by task and trial by
    trial."""
    if run == "0":
        model, plan = "scripted", [(1, ("L", "W"))]
    elif run in ("1", "2"):
        model, plan = "real", [(int(run), ("L", "W"))]
    elif run == "3":
        model, plan = "real", [(1, ("W0",)), (2, ("W0",))]
    else:
        raise SystemExit(f"no run {run!r}: runs are 0, 1, 2 and 3")
    out = []
    for trial, arms in plan:
        for i, task in enumerate(TASKS):
            order = arms if (i + trial) % 2 == 1 else tuple(reversed(arms))
            for arm in order:
                out.append({"task": task, "arm": arm, "trial": trial})
    return model, out


def state(ledger, label, model, task, arm, trial):
    mine = [e for e in ledger if (e["label"], e["model"], e["task"], e["arm"], e["trial"]) == (label, model, task, arm, trial)]
    done = [e for e in mine if e["kind"] in ("pass", "fail")]
    tries = [e for e in mine if e["kind"].startswith("claim-")]
    return done, tries


def spent(ledger, label):
    """The most requests the round's real trials could have used: every claim at
    its full --max-calls."""
    return sum(e["calls"] for e in ledger if e["label"] == label and e["model"] == "real" and e["kind"].startswith("claim-"))


def read_names(path):
    if path:
        with open(path) as f:
            return f.read().split()
    return fetch_names()


def fetch_names():
    repo = os.environ["GITHUB_REPOSITORY"]
    wf = os.environ.get("R18_WORKFLOW", "round18.yml")
    gh = lambda path, jq: subprocess.run(
        ["gh", "api", "--paginate", path, "--jq", jq], check=True, capture_output=True, text=True
    ).stdout.split()
    names = []
    for run_id in gh(f"repos/{repo}/actions/workflows/{wf}/runs?per_page=100", ".workflow_runs[].id"):
        names += gh(f"repos/{repo}/actions/runs/{run_id}/artifacts?per_page=100", ".artifacts[].name")
    return names


def cmd_names(_):
    print("\n".join(fetch_names()))


def cmd_plan(a):
    ledger = parse(read_names(a.names))
    model, trials = trials_of(a.run)
    todo, notes = [], []
    for t in trials:
        done, tries = state(ledger, a.label, model, t["task"], t["arm"], t["trial"])
        if done:
            notes.append(f"{t['task']} {t['arm']} trial {t['trial']}: done ({done[0]['kind']})")
        elif len(tries) >= TRIES:
            notes.append(f"{t['task']} {t['arm']} trial {t['trial']}: {TRIES} tries used, VOID")
        else:
            todo.append(t)
    for n in notes:
        print("skip: " + n, file=sys.stderr)
    if model == "real" and todo:
        if a.ceiling <= 0:
            raise SystemExit("refused: a real run needs the request ceiling agreed with the owner "
                             "(the repository variable ROUND18_CEILING)")
        used = spent(ledger, a.label)
        need = len(todo) * a.max_calls
        if used + need > a.ceiling:
            raise SystemExit(f"refused: {len(todo)} trials at --max-calls {a.max_calls} could use {need} requests; "
                             f"{used} are claimed already and the ceiling is {a.ceiling}")
        print(f"ceiling: {used} claimed + {need} this run <= {a.ceiling}", file=sys.stderr)
    print(json.dumps({"model": model, "count": len(todo), "matrix": {"include": todo}}))


def cmd_gate(a):
    ledger = parse(read_names(a.names))
    done, tries = state(ledger, a.label, a.model, a.task, a.arm, a.trial)
    if done:
        print(f"skip: this trial has a record already ({done[0]['kind']})")
        return
    if len(tries) >= TRIES:
        print(f"skip: {TRIES} tries used; the trial is VOID")
        return
    if a.model == "real" and a.attempt > 1:
        # A re-run of failed jobs was not in the plan's sum. Two may start at
        # the same moment, so each leaves room for the other.
        used = spent(ledger, a.label)
        if used + 2 * a.max_calls > a.ceiling:
            raise SystemExit(f"refused: re-running this trial could pass the ceiling "
                             f"({used} claimed, --max-calls {a.max_calls}, ceiling {a.ceiling})")
    print("run")


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("names").set_defaults(fn=cmd_names)
    for name, fn in (("plan", cmd_plan), ("gate", cmd_gate)):
        s = sub.add_parser(name)
        s.set_defaults(fn=fn)
        s.add_argument("--label", required=True)
        s.add_argument("--max-calls", type=int, required=True)
        s.add_argument("--ceiling", type=int, default=0)
        s.add_argument("--names", help="a file of artifact names (default: ask GitHub)")
    plan = sub.choices["plan"]
    plan.add_argument("--run", required=True)
    gate = sub.choices["gate"]
    gate.add_argument("--model", required=True, choices=("scripted", "real"))
    gate.add_argument("--task", required=True, choices=TASKS)
    gate.add_argument("--arm", required=True, choices=("L", "W", "W0"))
    gate.add_argument("--trial", type=int, required=True)
    gate.add_argument("--attempt", type=int, default=1)
    a = p.parse_args()
    if not re.fullmatch(r"[a-z0-9-]+", a.label if hasattr(a, "label") else "x"):
        raise SystemExit("a label is lower-case letters, digits and dashes")
    a.fn(a)


if __name__ == "__main__":
    main()
