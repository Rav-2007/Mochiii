#!/usr/bin/env bash
# One Round 18 trial (docs/SWARM_DESIGN.md, "Amendment: Round 18 runs on GitHub
# Actions"): one task, one arm, through the real command line, graded by the
# task's hidden tests in the sandbox. Writes one JSON record to $R18_OUT.
#
# The record's "outcome" is pass, fail or void. A void is not a trial: the
# sandbox could not run, the provider did not answer the probes or ended the
# run, or the starting project did not build. The workflow runs it again (three
# tries in all); the verdict leaves it out. A run past its time limit is a fail,
# not a void: slowness is what the round measures.
#
# Environment:
#   R18_TASK      a task folder under daemon/testdata/tasks
#   R18_ARM       L (one long task), W (/swarm), W0 (/swarm with its four extras off)
#   R18_MODEL     scripted | real
#   R18_MOCHIII   the mochiii binary under test
#   R18_GRADE     the grading binary (go test -c -tags eval -o ... ./daemon)
#   R18_FAKE      the scripted model's binary (scripted only)
#   R18_CALLS     the trial's --max-calls
#   R18_USD       the swarm's --max-usd (W, W0)
#   R18_OUT       where the record goes
#   R18_TRIAL     the trial's number (1, 2, ...), recorded
#   R18_LIMIT     seconds the mochiii command may run (default 6000, under the
#                 job's 120 minutes, so the record is always written)
#   R18_REF_ROOT  the checkout of the commit under test (W0 only: its
#                 models.agent.json, with the extras turned off)
#   R18_COMMIT    the commit under test, recorded
#   R18_LABEL     the round's label, recorded (the workflow's input)
#   real only:    MOCHIII_API_KEY, MOCHIII_API_BASE, MOCHIII_MODEL
set -uo pipefail

repo=$(cd "$(dirname "$0")/../.." && pwd)
tasks=$repo/daemon/testdata/tasks
work=${RUNNER_TEMP:-$(mktemp -d)}/r18-$R18_TASK-$R18_ARM
rm -rf "$work"
mkdir -p "$work/home" "$work/bin"
ws=$work/project
out=$(realpath -m "$R18_OUT")

record() { # outcome reason [extra json fields]
  python3 - "$out" "$1" "$2" "${3:-{\}}" <<'PY'
import json, os, sys
path, outcome, reason, extra = sys.argv[1], sys.argv[2], sys.argv[3], json.loads(sys.argv[4])
rec = {"schema": 1, "label": os.environ.get("R18_LABEL", ""), "task": os.environ["R18_TASK"], "arm": os.environ["R18_ARM"],
       "trial": int(os.environ.get("R18_TRIAL", "1")), "model_kind": os.environ["R18_MODEL"],
       "model": os.environ.get("MOCHIII_MODEL", ""), "commit": os.environ.get("R18_COMMIT", ""),
       "outcome": outcome, "reason": reason}
rec.update(extra)
with open(path, "w") as f:
    json.dump(rec, f, indent=1)
print(json.dumps(rec))
PY
}

# The long task a person would start for each task; a swarm takes the task as
# its goal.
case "$R18_TASK" in
  wide_status_on_hold) mode=task ;;
  wide_three_symptoms) mode=debug ;;
  wide_webhook_contract) mode=fix ;;
  wide_one_retry_rule) mode=refactor ;;
  wide_four_endpoints) mode=task ;;
  wide_rule_four_packages) mode=fix ;;
  *) record void "no mode for task $R18_TASK"; exit 0 ;;
esac

# The project: the task's prepare.sh builds it (the wide base under its own
# files), in a folder of its own.
mkdir -p "$ws"
fixture=$tasks/$R18_TASK
if [ -f "$fixture/prepare.sh" ]; then
  (cd "$ws" && FIXTURE=$fixture bash "$fixture/prepare.sh") || { record void "prepare.sh failed"; exit 0; }
else
  cp -R "$fixture/workspace/." "$ws/"
fi

# The binary and its settings. L and W use the config built into the binary,
# as a person's install does. W0 alone gets a models.json beside it (the first
# place the daemon looks): the same commit's models.agent.json -- the file the
# built-in copy is made from -- with the four extras turned off.
cp "$R18_MOCHIII" "$work/bin/mochiii"
if [ "$R18_ARM" = W0 ]; then
  agent=${R18_REF_ROOT:?W0 needs R18_REF_ROOT, the commit under test}/models.agent.json
  python3 - "$agent" "$work/bin/models.json" <<'PY' || { record void "could not turn the extras off"; exit 0; }
import json, sys
c = json.load(open(sys.argv[1]))
c.setdefault("mcp", {}).setdefault("swarm", {}).update({"race": False, "notes": False, "replan": False, "steering": False})
json.dump(c, open(sys.argv[2], "w"), indent=1)
PY
fi

export HOME=$work/home XDG_CONFIG_HOME=$work/home/.config XDG_CACHE_HOME=$work/home/.cache XDG_DATA_HOME=$work/home/.local/share

# The model: the scripted one on this machine, or the provider named for the
# round, probed first (three tries, a minute apart).
fake_pid=
if [ "$R18_MODEL" = scripted ]; then
  rm -f "$work/fake.addr"
  "$R18_FAKE" -fixture "$fixture" -base "$repo/daemon/testdata/wide-base" -addr-file "$work/fake.addr" \
    > "$work/fake.log" 2>&1 &
  fake_pid=$!
  for _ in $(seq 50); do [ -s "$work/fake.addr" ] && break; sleep 0.1; done
  [ -s "$work/fake.addr" ] || { record void "the scripted model did not start"; exit 0; }
  export MOCHIII_API_BASE=$(cat "$work/fake.addr") MOCHIII_API_KEY=dummy MOCHIII_MODEL=scripted
else
  : "${MOCHIII_API_KEY:?the real arm needs MOCHIII_API_KEY}" "${MOCHIII_API_BASE:?and MOCHIII_API_BASE}" "${MOCHIII_MODEL:?and MOCHIII_MODEL}"
  ok=
  for _ in 1 2 3; do
    if curl -fsS -m 60 -o /dev/null "$MOCHIII_API_BASE/chat/completions" \
      -H "Authorization: Bearer $MOCHIII_API_KEY" -H "Content-Type: application/json" \
      -d "{\"model\":\"$MOCHIII_MODEL\",\"max_tokens\":1,\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"; then
      ok=1; break
    fi
    sleep 60
  done
  [ -n "$ok" ] || { record void "the provider did not answer the probes"; exit 0; }
fi
trap '[ -n "$fake_pid" ] && kill "$fake_pid" 2>/dev/null' EXIT

# The sandbox's build cache is warmed before the clock starts, and the starting
# project must build and pass there (the hidden tests are not in it yet).
# The grader runs from daemon/, where the task fixtures' paths start.
if ! (cd "$repo/daemon" && R18_STEP=warm R18_DIR=$ws "$R18_GRADE" -test.run '^TestRound18Step$') > "$work/warm.log" 2>&1; then
  if grep -q "NO SANDBOX" "$work/warm.log"; then
    record void "no working sandbox on this machine"
  else
    record void "the starting project does not build and pass in the sandbox: $(tail -c 400 "$work/warm.log")"
  fi
  exit 0
fi
# The machine's own build cache is warmed too, under the HOME the trial runs
# with. A swarm's join runs its checks on the machine, not in the sandbox
# (joinChecker), as a writer's finish runs its unit's check (unitCheckAtFinish),
# and this HOME starts empty where a person's is warm: in round18-lean Run 1
# the first join check took 9 to 25 seconds, the next ones under one. A long
# task runs its commands in the sandbox, so this changes nothing for it. Go's
# cache serves a copy in any folder; nothing is run (-run '^$' builds the tests
# without running one).
if [ -f "$ws/go.mod" ] && command -v go >/dev/null 2>&1; then
  (cd "$ws" && go build ./... && go test -run '^$' ./...) >> "$work/warm.log" 2>&1 || true
fi

goal=$(cat "$fixture/task.txt")
cd "$ws"
limit=${R18_LIMIT:-6000}
start=$(date +%s.%N)
case "$R18_ARM" in
  L)
    timeout -k 30 "$limit" "$work/bin/mochiii" -p "$goal" --task "$mode" --allow edit,run --max-calls "$R18_CALLS" --output json \
      > "$work/result.json" 2> "$work/run.log"
    code=$? ;;
  W|W0)
    timeout -k 30 "$limit" "$work/bin/mochiii" --swarm "$goal" --allow edit,run --max-usd "$R18_USD" --max-calls "$R18_CALLS" \
      --output stream-json > "$work/stream.jsonl" 2> "$work/run.log"
    code=$?
    # The result is the stream's last line.
    tail -n 1 "$work/stream.jsonl" > "$work/result.json" ;;
  *) record void "no arm $R18_ARM"; exit 0 ;;
esac
end=$(date +%s.%N)
cd "$repo"

# Graded in the sandbox, with the hidden tests added.
grade=$(cd "$repo/daemon" && R18_STEP=grade R18_DIR=$ws R18_TASK=$R18_TASK "$R18_GRADE" -test.run '^TestRound18Step$' -test.v 2>&1 |
  sed -n 's/^ROUND18_GRADE //p' | tail -n 1)
[ -n "$grade" ] || grade='{"pass":false,"reason":"the grader printed nothing"}'

extra=$(python3 - "$work" "$start" "$end" "$code" "$grade" <<'PY'
import json, sys
work, start, end, code, grade = sys.argv[1], float(sys.argv[2]), float(sys.argv[3]), int(sys.argv[4]), json.loads(sys.argv[5])
res = {}
try:
    res = json.load(open(work + "/result.json"))
except Exception:
    pass
usage = res.get("usage") or {}
most = 0
try:
    for line in open(work + "/stream.jsonl"):
        ev = json.loads(line)
        st = ev.get("swarm") if isinstance(ev, dict) else None
        if st:
            running = [u for u in st.get("units") or [] if u.get("status") == "running"]
            most = max(most, len(running))
except FileNotFoundError:
    pass
stop = res.get("stop", "")
if code in (124, 137):
    stop = "time_limit"
print(json.dumps({
    "pass": bool(grade.get("pass")), "grade_reason": grade.get("reason", ""),
    "seconds": round(end - start, 1), "exit": code, "stop": stop,
    "calls": usage.get("calls", 0), "prompt_tokens": usage.get("prompt_tokens", 0),
    "completion_tokens": usage.get("completion_tokens", 0),
    "tokens": usage.get("prompt_tokens", 0) + usage.get("completion_tokens", 0),
    "cost_usd": usage.get("cost_usd", 0), "cost_missing": usage.get("cost_missing", False),
    "most_workers_at_once": most, "swarm_phase": (res.get("swarm") or {}).get("phase", ""),
}))
PY
)
# The provider ending the run makes it no trial, whatever the grade (the
# protocol of Rounds 15 to 17).
stop=$(echo "$extra" | python3 -c 'import json,sys; print(json.load(sys.stdin)["stop"])')
case "$stop" in
  incomplete:provider_error*|error:*) record void "the provider or the daemon ended the run: $stop" "$extra"; exit 0 ;;
esac
if [ "$(echo "$extra" | python3 -c 'import json,sys; print(json.load(sys.stdin)["pass"])')" = True ]; then
  record pass "" "$extra"
else
  record fail "$(echo "$extra" | python3 -c 'import json,sys; d=json.load(sys.stdin); print("ran past its time limit" if d["stop"] == "time_limit" else (d["grade_reason"] or d["stop"]))')" "$extra"
fi
