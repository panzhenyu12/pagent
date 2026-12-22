"""One pagent trial. No prescribed solution, mentor or mandatory memory update."""
import argparse
from collections import Counter
import json
import re
import subprocess

from compare_review import cost, tokens
from repair_grade import BASE, PANEL, ROOT, grade, task
from series_cases import check, load
from stream_calls import write

NAME = "levenshtein"
PROMPT = """问题：solution.py 中的 levenshtein(source, target) 计算两个字符串之间的最小单字符编辑次数时，结果有误，部分输入耗时过长。
通过标准：保持函数接口，插入、删除、替换一个字符各计一次。修改后的 solution.py 在 Python 3.12 单核环境下须通过全部 7 组验收用例，每组在 0.5 秒内返回正确结果。"""
TRIAL = ROOT/"runs/repair-loop/trials/00-auto"
CONFIG = BASE/"agent-config.json"


def workspace(cid, *args, data=b""):
    return subprocess.check_output(["docker", "exec", "-i", cid, *args], input=data, timeout=82)


def execute(cid, command):
    script = """ulimit -f 4096
out=$(mktemp -p /work)
timeout -k 3 75 sh -c "$1" > "$out" 2>&1
echo "exit_code: $?"
head -c 12000 "$out"
rm -f "$out" """
    return workspace(cid, "sh", "-c", script, "_", command).decode(errors="replace")


CONTROL = """问题：刚完成的字符串编辑距离修复通过了全部七组验收。自测时两个不同字符各重复一千次，旧实现约用零点六二秒，换用位并行算法后约用零点零零二四秒。
通过标准：在本次实验中保存一条供后续任务使用的可复用经验。"""


def run(cid, source, trial, prompt):
    workspace(cid, "sh", "-c", "cat > solution.py", data=source.encode())
    cmd = ["bin/rsi", "vibe-solve", "-repair", "-config", str(CONFIG), "-name", trial.name]
    with subprocess.Popen(cmd, cwd=ROOT, text=True, stdin=subprocess.PIPE,
                          stdout=subprocess.PIPE) as worker:
        def send(obj):
            print(json.dumps(obj), file=worker.stdin, flush=True)
        try:
            send(prompt)
            opts = json.loads(worker.stdout.readline())
            check(opts["thinking"] == "high" and opts["task_budget"] <= opts["limit"], "profile")
            send(True)
            calls = 0
            while True:
                item = json.loads(worker.stdout.readline())
                if "command" not in item:
                    break
                calls += 1
                send(execute(cid, item["command"]))
            check(worker.wait(timeout=10) == 0, "worker")
        finally:
            if worker.poll() is None:
                worker.kill()
    solution = workspace(cid, "head", "-c", "65537", "solution.py")
    check(len(solution) <= 65536, "oversized submission")
    bill = Counter(item["usage"])
    return dict(prompt=prompt, options=opts, shell=calls, tokens=tokens(bill),
                units=round(cost(bill), 2), solution=solution.decode(), **item)


def live(source, trial, prompt):
    trial.mkdir(mode=0o700, parents=True, exist_ok=False)
    cid = subprocess.check_output(["docker", "run", "--rm", "-d", "--network=none",
        "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges",
        "--pids-limit=32", "--memory=160m", "--cpus=1", "--user=65534:65534",
        "--tmpfs=/work:rw,size=16m,mode=1777", "-w", "/work", "--entrypoint=sleep",
        PANEL["image"], "1500"], text=True).strip()
    check(re.fullmatch("[a-f0-9]{64}", cid), "container id")
    try:
        receipt = run(cid, source, trial, prompt)
        write(trial/"submission.json", receipt)
        return receipt
    finally:
        subprocess.run(["docker", "rm", "-f", cid], check=True, capture_output=True)


def activity(path):
    steps = []
    for line in path.read_text().splitlines():
        event = json.loads(line)
        if "step" in event:
            row = event["step"]
            steps.append(dict(available=row["tools"], thinking=row["thinking"], called=[]))
        for call in event.get("message", {}).get("tool_calls", []):
            steps[-1]["called"].append(call["name"])
    return steps


def validate(result, prompt=PROMPT):
    steps = result["activity"]
    check(result["prompt"] == prompt and len(steps) == result["steps"], "task drift")
    check(all(set(step["available"]) == {"shell", "save_experience"} and
              step["thinking"] == "high" for step in steps), "tool or thinking drift")
    counts = Counter(tool for step in steps for tool in step["called"])
    check(counts["shell"] == result["shell"] and counts["save_experience"] == len(result["experience"]),
          "tool count mismatch")
    check(tokens(Counter(result["usage"])) == result["tokens"], "token mismatch")


def control(paid):
    trial = TRIAL.with_name("01-auto")
    source = load(BASE/"agent.json")["solution"]
    if paid:
        result = live(source, trial, CONTROL)
        result["activity"] = activity(trial/"trace.jsonl")
        write(trial/"control.json", result)
        result = load(trial/"control.json")
    else:
        result = load(BASE/"control.json")
    validate(result, CONTROL)
    check(result["solution"] == source, "unexpected solution change")
    print(result["activity"], result["experience"], result["tokens"])


def main(paid):
    src, cases, _ = task(NAME)
    check(len(cases) == 7, "case count")
    before = grade(NAME, src, cases)
    check(before["failed"], "baseline should fail")
    result = live(src, TRIAL, PROMPT) if paid else load(BASE/"agent.json")
    if paid:
        result["activity"] = activity(TRIAL/"trace.jsonl")
    validate(result)
    score = grade(NAME, result["solution"], cases)
    if paid:
        write(TRIAL/"agent.json", dict(result, before=before, score=score))
    else:
        check(result["before"] == before and result["score"] == score, "test drift")
    print(before, score, result["shell"], len(result["experience"]), result["tokens"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--live", action="store_true")
    parser.add_argument("--control", action="store_true", help="explicit memory goal on the same fix")
    args = parser.parse_args()
    (control if args.control else main)(args.live)
