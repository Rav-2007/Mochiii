#!/usr/bin/env python3
"""Round 18's verdict (docs/SWARM_DESIGN.md, "Round 18" and its amendment).

  verdict.py DIR...            the rule, from every record found under DIR...
  verdict.py --scripted DIR... Run 0: every scripted trial must have passed

A record is one trial's JSON, written by scripts/round18/trial.sh. VOID records
are not trials and are left out. L and W are compared on the trials both arms
have, so a trial one arm lost to the provider does not count against either.

The rule (written 2026-12-22, before any code): the README may say /swarm
finishes wide tasks sooner only if all four hold:
  1. W solves at least as many trials as L;
  2. W's median wall-clock time is at most 0.6 times L's;
  3. W's tokens per solved task are at most 1.5 times L's;
  4. in at least half of W's trials, two or more workers ran at the same time.
If W solves at least two fewer, the README says so. Otherwise: "no measured
difference". W0 is reported, not ruled on.

The median is over every trial of the arm, solved or not, and tokens per solved
task are every token of the arm's trials over its solved trials.
"""
import json
import os
import statistics
import sys


def load(dirs):
    recs = []
    for d in dirs:
        for root, _, files in os.walk(d):
            for f in files:
                if not f.endswith(".json"):
                    continue
                try:
                    r = json.load(open(os.path.join(root, f)))
                except (OSError, ValueError):
                    continue
                if isinstance(r, dict) and r.get("schema") == 1 and "arm" in r:
                    recs.append(r)
    return recs


def arm_stats(rs):
    solved = sum(1 for r in rs if r["outcome"] == "pass")
    tokens = sum(r.get("tokens", 0) for r in rs)
    return {
        "trials": len(rs),
        "solved": solved,
        "median_seconds": statistics.median([r["seconds"] for r in rs]) if rs else None,
        "tokens_per_solved": tokens / solved if solved else None,
        "parallel_share": (sum(1 for r in rs if r.get("most_workers_at_once", 0) >= 2) / len(rs)) if rs else None,
        "cost_usd": round(sum(r.get("cost_usd", 0) for r in rs), 4),
        "cost_missing": any(r.get("cost_missing") for r in rs),
    }


def scripted(recs):
    # A VOID an earlier try left is no result when a later try of the same
    # trial has one.
    rs = [r for r in recs if r.get("model_kind") == "scripted"]
    decided = {(r["task"], r["arm"], r["trial"]) for r in rs if r["outcome"] != "void"}
    rs = [r for r in rs if r["outcome"] != "void" or (r["task"], r["arm"], r["trial"]) not in decided]
    bad = [r for r in rs if r["outcome"] != "pass"]
    for r in sorted(rs, key=lambda r: (r["task"], r["arm"])):
        print(f"{r['task']:26} {r['arm']:3} {r['outcome']:5} {r['seconds'] if 'seconds' in r else '-':>7}s  {r.get('reason', '')}")
    if not rs:
        raise SystemExit("no scripted records")
    if bad:
        raise SystemExit(f"Run 0 FAILED: {len(bad)} of {len(rs)} scripted trials did not pass")
    print(f"Run 0 passed: {len(rs)} of {len(rs)} scripted trials")


def verdict(recs):
    real = [r for r in recs if r.get("model_kind") == "real"]
    if not real:
        raise SystemExit("no real-model records")
    counted = [r for r in real if r["outcome"] in ("pass", "fail")]
    # Only the records that count must agree. A VOID is no trial: its try
    # never reached the model, so it cannot mix two models' results. (A model
    # name pasted with a tab voided a whole run on 2026-12-31, and then this
    # refused every verdict of the round.)
    for key in ("commit", "model", "label"):
        seen = sorted({r.get(key, "") for r in counted})
        if len(seen) > 1:
            raise SystemExit(f"refused: the records name {len(seen)} different {key}s: {seen}")
    keys = {}
    for r in counted:
        k = (r["task"], r["arm"], r["trial"])
        if k in keys:
            raise SystemExit(f"refused: two records for {k}")
        keys[k] = r
    voids = len(real) - len(counted)

    pairs = sorted({(t, n) for (t, a, n) in keys if a == "L"} & {(t, n) for (t, a, n) in keys if a == "W"})
    unpaired = sorted(k for k in keys if k[1] in ("L", "W") and (k[0], k[2]) not in pairs)
    L = arm_stats([keys[(t, "L", n)] for t, n in pairs])
    W = arm_stats([keys[(t, "W", n)] for t, n in pairs])
    W0 = arm_stats([r for k, r in keys.items() if k[1] == "W0"])

    rules = {
        "1 W solves at least as many": W["solved"] >= L["solved"],
        "2 W median time <= 0.6 x L": None not in (W["median_seconds"], L["median_seconds"])
        and W["median_seconds"] <= 0.6 * L["median_seconds"],
        "3 W tokens per solved <= 1.5 x L": W["tokens_per_solved"] is not None
        and (L["tokens_per_solved"] is None or W["tokens_per_solved"] <= 1.5 * L["tokens_per_solved"]),
        "4 two or more workers at once in half of W": W["parallel_share"] is not None and W["parallel_share"] >= 0.5,
    }
    if not pairs:
        result = "no paired trials: nothing to rule on"
    elif W["solved"] <= L["solved"] - 2:
        result = "W solves fewer: the README says so, and every task W lost is diagnosed from its ledger"
    elif all(rules.values()):
        result = "the README may say /swarm finishes wide tasks sooner"
    else:
        result = "no measured difference"

    head = (counted or real)[0]
    print(f"commit {head.get('commit')}  model {head.get('model')}  label {head.get('label')}")
    print(f"paired trials: {len(pairs)}  VOID records left out: {voids}  unpaired: {unpaired or 'none'}")
    for name, s in (("L", L), ("W", W), ("W0 (reported)", W0)):
        print(f"{name:14} {json.dumps(s)}")
    for t, n in pairs:
        l, w = keys[(t, "L", n)], keys[(t, "W", n)]
        print(f"  {t:26} t{n}  L {l['outcome']:4} {l['seconds']:>7}s {l.get('tokens', 0):>8}tok   "
              f"W {w['outcome']:4} {w['seconds']:>7}s {w.get('tokens', 0):>8}tok {w.get('most_workers_at_once', 0)} at once")
    for k, v in rules.items():
        print(f"  rule {k}: {'holds' if v else 'does not hold'}")
    print("VERDICT: " + result)


def main():
    args = sys.argv[1:]
    if not args or args[0] in ("-h", "--help"):
        print(__doc__)
        return
    if args[0] == "--scripted":
        scripted(load(args[1:]))
    else:
        verdict(load(args))


if __name__ == "__main__":
    main()
