"""Score saved diffs separately. Run controls first. No solver or model requests."""
import importlib.util
import json
import os
import subprocess
import time

from vibe_data import selection, HOME, UPSTREAM, VISIBLE, fingerprint, panel, require, write
from vibe_run import ARMS, TRIALS, container, docker, ready

HIDDEN = ["install_config","patch","test_patch","PASS_TO_PASS","FAIL_TO_PASS"]
GRADES = HOME/"grades"


def official():
    root = HOME/"upstream"
    rel = "VibeMemBench/scripts/vendor"
    def git(*args):
        return subprocess.check_output(["git","-C",str(root),*args]).decode().strip()
    require(git("rev-parse","HEAD")==UPSTREAM and not git("status","--porcelain","--",rel),
            "unexpected evaluator revision")
    spec = importlib.util.spec_from_file_location("vibe_official",root/rel/"eval.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def score(mod, task, output):
    parsed = mod.get_parser(task["install_config"]["log_parser"])(output)
    actual = {mod._normalize_test_name(k):v for k,v in parsed.items()}
    passed = sorted(k for k,v in actual.items() if v=="PASSED")
    def names(key):
        return [mod._normalize_test_name(x) for x in task[key]]
    new, old = names("FAIL_TO_PASS"), names("PASS_TO_PASS")
    require(new,"missing transition")
    return dict(match=passed==sorted(old+new),new=len(new),fixed=len(set(new)&set(passed)),
                old=len(old),lost=len(set(old)-set(passed)),parsed=len(actual))


def grade(mod, task, key):
    folder = GRADES/key
    folder.mkdir(exist_ok=True,parents=True)
    gold = key.endswith("-gold")
    if gold:
        patch = task["patch"].encode()
    else:
        src = TRIALS/key
        receipt = json.loads((src/"receipt.json").read_text())
        require(receipt["patch"]==fingerprint(src/"edit.diff"),"patch changed")
        patch = (src/"edit.diff").read_bytes()
    with container(task,grading=True) as (cid, image):
        if not gold:
            require(receipt["image"]==image,"image changed")
        # Refresh image-layer file stat data exactly as the upstream grader
        # does. Only the new, unmounted grading container is modified.
        docker("exec",cid,"git","reset","--hard","HEAD")
        logs = []
        stage = "empty"
        if patch.strip():
            for stage, data in [("apply",patch),("tests",task["test_patch"].encode())]:
                result = docker("exec","-i",cid,"git","apply","-v","--3way","--recount",
                                "--ignore-space-change","--whitespace=nowarn","-",data=data,check=False)
                logs.append(result.stdout+result.stderr)
                if result.returncode:
                    break
            else:
                stage = "run"
                commands = mod.normalize_command_list(task["install_config"]["test_cmd"],
                                                       "test_cmd",task["instance_id"])
                result = docker("exec",cid,"bash","-c","set -e\n"+"\n".join(commands),
                                check=False,timeout=1000)
                logs.append(result.stdout+result.stderr)
        contents = b"\n".join(logs)
        (folder/"test.log").write_bytes(contents)
        counts = score(mod,task,contents.decode(errors="replace"))
        status = dict(key=key,stage=stage,image=image,code=result.returncode if logs else None,
                      **counts)
        write(folder/"result.json",status)
        print(key,stage,counts,flush=True)


def main(watch, selected=None):
    os.umask(0o077)
    mod = official()
    tasks = panel(VISIBLE+HIDDEN)
    selected = selection(tasks) if selected is None else set(selected)
    require(selected and selected <= set(range(len(tasks))), 'invalid task subset')
    until = time.monotonic()+10800
    while True:
        complete = 0
        for i in sorted(selected):
            task = tasks[i]
            for arm in ("gold",*ARMS):
                key = f"{i:02d}-{arm}"
                if (GRADES/key/"result.json").exists():
                    complete += 1
                    continue
                if arm!="gold" and not (TRIALS/key/"receipt.json").exists():
                    continue
                if ready(task):
                    grade(mod,task,key)
                    complete += 1
        if complete==len(selected)*(1+len(ARMS)) or not watch:
            return
        require(time.monotonic()<until,"evaluation incomplete")
        time.sleep(25)


if __name__=="__main__":
    import argparse
    parser = argparse.ArgumentParser()
    parser.add_argument("--watch",action="store_true")
    parser.add_argument("--only",type=int,nargs="+")
    args = parser.parse_args()
    main(args.watch,args.only)
