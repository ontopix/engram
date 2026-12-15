"""Fast checks without credentials, GitHub or the Engram binary."""
import argparse
from collections import Counter
import json
import subprocess
import unittest
from unittest.mock import Mock, patch

import load


class TrialTests(unittest.TestCase):
    def test_schedule(self):
        args = argparse.Namespace(agents=10, rate=10, duration=load.duration("2m"), burst=2)
        rows = list(load.schedule(args))
        self.assertEqual(len(rows), 20)
        self.assertEqual([r["due"] for r in rows], [12 * (i // 2) for i in range(20)])
        self.assertEqual([r["agent"] for r in rows], list(range(10)) * 2)
        args.duration, args.rate, args.burst = 5, 25, 2
        self.assertEqual([r["due"] for r in load.schedule(args)], [0, 0, 4.8])

    def test_reconcile(self):
        rows = [dict(marker="a", outcome="ack"), dict(marker="b", outcome="ack")]
        result = load.reconcile(rows, {"a", "c"}, Counter("aacd"), {"c"})
        self.assertEqual(result, dict(present=2, missing=["b"], unacknowledged=["c"],
                                      changed=["c"], history_mismatch=["a", "d"]))

    def test_window_excludes_drain_and_failed_attempts(self):
        rows = [dict(outcome="ack", start=0, end=3, calls=[]),
                dict(outcome="ack", start=1, end=8, calls=[]),
                dict(outcome="blocked", calls=[]), dict(outcome="busy", calls=[]),
                dict(outcome="sync/trust", start=0, end=2, calls=[])]
        m = load.summarize(rows, 5, 3)
        self.assertEqual((m["offered"], m["started"], m["ack"], m["ack_in_window"]), (5, 3, 2, 1))
        self.assertEqual((m["ack_per_min"], m["drained_per_min"]), (12, 15))
        self.assertEqual(m["ack_seconds"], dict(p50=3, p95=7, max=7))
        empty = dict(workload="local", metrics=load.summarize([], 5, 0))
        delta = load.compare(empty, dict(workload="local", metrics=m))
        self.assertEqual((delta["busy"], delta["ack_in_window"], delta["ack_per_min"]), (1, 1, 12))
        with self.assertRaises(RuntimeError):
            load.compare({"workload": "other"}, {"workload": "local"})

    def test_waiting_arrivals_coalesce_without_double_counting_the_writer(self):
        rows = [dict(marker=str(i), agent=0, due=i, calls=[]) for i in range(4)]
        trial = Mock()
        trial.sync.return_value = "ack"
        with patch("load.time.monotonic", return_value=10):
            load.queued_writer(trial, rows, 0)
        self.assertEqual(trial.accept.call_count, 4)
        trial.sync.assert_called_once_with(0, rows[-1]["calls"], drain=True)
        for i, row in enumerate(rows):
            row["start"], row["end"] = i + 1, 11
        m = load.summarize(rows, 10, 1)
        self.assertEqual((m["accepted"], m["ack"], m["batches"], m["peak_active"]), (4, 4, 1, 1))
        self.assertEqual(m["since_arrival_seconds"]["max"], 11)

    def test_failed_acceptance_preserves_prior_work_and_blocks_the_rest(self):
        trial = Mock()
        trial.accept.side_effect = [None, RuntimeError("commit/conflict")]
        rows = [dict(marker=str(i), agent=0, due=i, calls=[]) for i in range(4)]
        with patch("load.time.monotonic", return_value=10):
            load.queued_writer(trial, rows, 0)
        self.assertEqual([r["outcome"] for r in rows], ["commit/conflict"] * 2 + ["blocked"] * 2)
        self.assertEqual(sum("accepted" in r for r in rows), 1)
        trial.sync.assert_not_called()

    def test_drain_requires_a_confirmed_batch(self):
        for result in [{"state": "idle"}, {"state": "drained", "batches": 0},
                       {"state": "drained", "batches": 1, "queue": {"state": "blocked"}}]:
            trial = Mock()
            trial.args.retries = 1
            trial.enc.return_value = result
            with self.assertRaises(RuntimeError):
                load.Trial.sync(trial, 1, [], drain=True)

    def test_queue_exclusion_pulls_before_retrying_the_original_batch(self):
        trial = load.Trial.__new__(load.Trial)
        trial.stores, trial.env = ["trial"], {}
        tip = b"b" * 40
        ready = {"state": "ready", "commits": 1}
        drained = {"state": "drained", "batches": 1, "queue": {"state": "empty", "commits": 0}}
        for retries, change, q, expected, ops in [
                (1, b"", ready, "ack", "pull status sync"),
                (1, b"", {"state": "blocked"}, "retry/queue", "pull status"),
                (1, b"changed", ready, "retry/keys", "pull"),
                (0, b"", ready, "conflict/superseded", "")]:
            trial.args = argparse.Namespace(retries=retries)
            trial.enc = Mock(side_effect=[RuntimeError("sync/conflict"), {"state": "pending"},
                                          {"state": "superseded"}, {"state": "integrated"},
                                          {"queue": q}, drained])
            with patch("load.subprocess.run", side_effect=[
                    subprocess.CompletedProcess([], 0, stdout=data) for data in (tip, change)]) as run:
                try:
                    result = trial.sync(0, [], drain=True)
                except RuntimeError as err:
                    result = str(err)
                self.assertEqual(result, expected)
                self.assertEqual([c.args[1] for c in trial.enc.call_args_list],
                                 "sync status recover".split() + ops.split())
                if retries:
                    self.assertIn(tip.decode() + "..HEAD", run.call_args.args[0])
                else:
                    run.assert_not_called()

    def test_settle_before_retry_and_stop_on_replay_or_uncertainty(self):
        for states, expected, operations in [
                (["pending", "confirmed"], "ack", "sync status recover"),
                (["pending", "superseded", "published"], "ack", "sync status recover sync"),
                (["bound", "published"], "ack", "sync status sync"),
                (["replay"], "conflict/replay", "sync status"),
                (["pending", RuntimeError("recover/conflict")], "recover/conflict", "sync status recover")]:
            with self.subTest(states=states):
                trial = Mock()
                trial.args.retries = 1
                trial.enc.side_effect = [RuntimeError("sync/conflict")] + [
                    {"state": s} if isinstance(s, str) else s for s in states]
                try:
                    actual = load.Trial.sync(trial, 3, [])
                except RuntimeError as err:
                    actual = str(err)
                self.assertEqual(actual, expected)
                self.assertEqual([c.args[1] for c in trial.enc.call_args_list], operations.split())

    @patch("load.subprocess.run")
    def test_only_a_fresh_private_repo_for_the_selected_account(self, run):
        def reply(obj, code=0):
            return subprocess.CompletedProcess([], code, json.dumps(obj).encode())

        user = reply(dict(login="owner"))
        repo = dict(id=1, private=True, full_name="owner/test", ssh_url="git@github.com:owner/test.git")
        run.side_effect = [user]
        with self.assertRaises(RuntimeError):
            load.create_private("other/test")
        run.side_effect = [user, reply({}, 1)]
        with self.assertRaises(RuntimeError):
            load.create_private("owner/test")
        for changed in (dict(id=2), dict(private=False), dict(full_name="owner/memory")):
            run.side_effect = [user, reply(repo), reply(dict(repo, **changed))]
            with self.assertRaises(RuntimeError):
                load.create_private("owner/test")
        run.side_effect = [user, reply(repo), reply(repo)]
        with patch("builtins.print"):
            self.assertEqual(load.create_private("owner/test"), repo["ssh_url"])
        self.assertIn("private=true", run.call_args_list[-2].args[0])
