"""Offline integrity checks for paired scoring and causal history selection."""
import unittest
from unittest.mock import patch
from types import SimpleNamespace

import vibe_data as data
import vibe_grade as grade
import vibe_run as run
import vibe_report as report
import vibe_series as series


class VibeTests(unittest.TestCase):
    def test_causal(self):
        target = dict(instance_id="a__b-10",problem_statement="Same title\nbody")
        history = {k:dict(title=title,files=[],observations="") for k,title in [
            ("a__b-9"," same title "),("a__b-1","older"),("a__c-2","foreign"),
            ("a__b-10","self"),("a__b-11","later")]}
        self.assertEqual(data.rank(target,history),(["a__b-1"],["a__b-9"]))

    def test_only_one_note(self):
        tasks = [dict(repo=k,problem_statement="issue",test_patch="hidden") for k in data.references()]
        jobs = list(run.jobs(tasks,[{"Text":"AUTO_NOTE"}]*12))
        self.assertEqual(len(set(k for k,_,_ in jobs)),36)
        for i,(key,t,prompt) in enumerate(jobs):
            self.assertNotIn("hidden",prompt)
            note = data.references()[t["repo"]]["note"]
            self.assertEqual(note in prompt,key.endswith("-human"))
            self.assertEqual("AUTO_NOTE" in prompt,key.endswith("-auto"))
            self.assertTrue(key.endswith(run.ARMS[(i//3+i%3)%3]))

    def test_sample_before_extraction(self):
        from pathlib import Path
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            ledger = SimpleNamespace(directory=Path(tmp),batch=lambda jobs:[j[0] for j in jobs])
            jobs = [(str(i),"prompt",True) for i in range(3)]
            self.assertEqual(data.extract_sample(ledger,jobs,{1}),{1:"1"})
            (Path(tmp)/"2.json").touch()
            self.assertEqual(data.extract_sample(ledger,jobs,{1}),{1:"1",2:"2"})
        tasks = [dict(repo=k,problem_statement="issue") for k in data.references()]
        subset = list(run.jobs(tasks,{1:{"Text":"note"}},{1}))
        self.assertEqual([key for key,_,_ in subset],["01-human","01-auto","01-none"])

    def test_command_is_data(self):
        with patch.object(run,"docker",return_value=SimpleNamespace(
                stdout=b"x"*12001,stderr=b"",returncode=1)) as call:
            cmd = "echo 'one'; echo two"
            result = run.execute("sandbox",cmd)
            self.assertIn("TRUNCATED",result)
            self.assertEqual(call.call_args.args[:2],("exec","sandbox"))
            self.assertEqual(call.call_args.args[-1],cmd)
            self.assertIn("exit_code: 1",result)

    def test_exact_pass_list(self):
        t = dict(install_config=dict(log_parser="p"),FAIL_TO_PASS=["new"],PASS_TO_PASS=["old"])
        mod = SimpleNamespace(get_parser=lambda name:lambda log:dict.fromkeys(log,"PASSED"),
                              _normalize_test_name=str.strip)
        self.assertTrue(grade.score(mod,t,["old","new "])["match"])
        self.assertFalse(grade.score(mod,t,["new"])["match"])
        self.assertFalse(grade.score(mod,t,["new","old","other"])["match"])

    def test_infrastructure_and_failures_cost(self):
        rows = []
        for i in range(12):
            row = dict(id=i,gold=dict(match=i>0,image=i),extraction={"output":1})
            for a in run.ARMS:
                row[a] = dict(image=i,harness="test",code=0,match=a=="auto",calls=4,
                              usage={"uncached_input":2,"output":4,"reasoning":3})
            rows.append(row)
        rows[2]["auto"]["code"] = 137
        result = report.summary(dict(rows=rows))
        self.assertEqual(result["paired"]["n"],10)
        self.assertEqual(result["paired"]["auto"]["win"],10)
        self.assertEqual(result["all_attempts"]["none"]["tokens"],72)
        self.assertEqual(result["all_attempts"]["none"]["units"],216)
        self.assertEqual(result["all_attempts"]["extraction"]["tokens"],12)

    def test_distinct_projects(self):
        plan = report.load(series.PLAN)
        rows = [dict(vul_id=t["id"],repo_slug=t["project"],cwe_id=s["category"],
                     human_patch="p",failing_tests="t",cve_id="id")
                for s in plan["series"] for t in s["tasks"]]
        self.assertEqual(series.verify(plan,rows)["projects"],12)
        plan["series"][1]["tasks"][2] = plan["series"][0]["tasks"][2]
        with self.assertRaises(ValueError):
            series.verify(plan,rows)


if __name__=="__main__":
    unittest.main()
