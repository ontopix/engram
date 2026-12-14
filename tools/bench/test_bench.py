"""Small checks for the measurement and comparison rules. No CLI binary required."""

import contextlib
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import bench
import report


class BenchmarkTests(unittest.TestCase):
    def test_isolated_environment(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(
                "os.environ", {"GIT_DIR": "foreign", "ENGRAM_STORE": "foreign", "HOME": "foreign"}):
            env = bench.environment(Path(tmp))
            self.assertNotIn("GIT_DIR", env)
            self.assertNotIn("ENGRAM_STORE", env)
            self.assertEqual(env["HOME"], str(Path(tmp) / "home"))
            self.assertEqual(env["GIT_ALLOW_PROTOCOL"], "file")

    def test_profile_counts_root_commands_only(self):
        events = [
            dict(event="start", sid="a", argv=["git", "-c", "a=b", "-C", "store", "cat-file", "--batch"]),
            dict(event="start", sid="a/b", argv=["git", "helper"]),
            dict(event="exit", sid="a/b", t_abs=2),
            dict(event="exit", sid="a", t_abs=3),
            dict(event="start", sid="c", argv=["git", "--no-pager", "fetch"]),
            dict(event="exit", sid="c", t_abs=1),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            trace = Path(tmp) / "events"
            trace.write_text("".join(json.dumps(e) + "\n" for e in events))
            actual = bench.git_profile(trace)
        self.assertEqual(actual["total"], 2)
        self.assertEqual(actual["commands"], {"cat-file": 1, "fetch": 1})
        self.assertEqual(actual["seconds"], {"cat-file": 3, "fetch": 1})

    def test_profile_excluded_and_phases_paired(self):
        rows = [dict(steps={"new": dict(seconds=a, peak_mib=2), "add": dict(seconds=b, peak_mib=3)})
                for a, b in ((1, 10), (10, 1), (2, 2))]
        rows.append(dict(steps={"new": dict(git=dict(total=6, commands={"cat-file": 4})),
                                "add": dict(git=dict(total=2, commands={}))}))
        result = report.summarize(rows)
        self.assertEqual(result["median_seconds"], 11)
        self.assertEqual(result["max_peak_mib"], 3)
        self.assertEqual(result["git"], 8)
        self.assertEqual(result["cat_file"], 4)

    def test_compare_keeps_nulls_and_trees_and_rejects_partial_runs(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            meta = dict(samples=1, fixtures={}, binaries={"baseline": {}, "candidate": {}})
            (root / "environment.json").write_text(json.dumps(meta))
            rows = []
            for label, oid in (("baseline", "a" * 40), ("candidate", "b" * 40)):
                for case in ("sync", "local", "replay", "race", "pull-push", "final-audit", "lock-timeout"):
                    for sample in (1, "profile"):
                        step = dict(seconds=1, peak_mib=1, git=dict(total=1, commands={}),
                                    response=dict(commit=oid, findings=None))
                        rows.append(dict(binary=label, case=case, sample=sample, steps={case: step},
                                         ids={oid: "<accepted>"}, tree="local", remote_tree="remote"))

            def compare():
                (root / "samples.jsonl").write_text("".join(json.dumps(r) + "\n" for r in rows))
                with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                    return report.report(root)

            self.assertEqual(compare(), 0)
            rows[-1]["steps"]["lock-timeout"]["response"]["findings"] = []
            self.assertEqual(compare(), 1)
            rows[-1]["steps"]["lock-timeout"]["response"]["findings"] = None
            rows[-2]["remote_tree"] = "different"
            self.assertEqual(compare(), 1)
            rows.pop()
            with self.assertRaisesRegex(ValueError, "incomplete"):
                compare()
