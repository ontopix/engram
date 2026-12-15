#!/usr/bin/env python3
"""Offline exercise of the encrypted data queue with real CLI processes."""
from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import resource
import runpy
import subprocess
import sys
import tempfile
import time
from types import SimpleNamespace


def main():
    if not __debug__ or len(sys.argv) != 2:
        raise SystemExit("use python3 -I -B tools/scoped/queue_rehearsal.py /absolute/path/to/engram")
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    binary = Path(sys.argv[1]).resolve(strict=True)
    lib = runpy.run_path(str(Path(__file__).with_name("load.py")))
    opts = SimpleNamespace(agents=2, github=None, binary=binary, shared=False)
    with tempfile.TemporaryDirectory(prefix="engram-q-", dir=Path("/tmp").resolve()) as tmp:
        tr = lib["Trial"](Path(tmp), opts)
        tr.setup()
        exercise(tr, lib["note"])
    print("PASS encrypted queue", flush=True)


def exercise(tr, note):
    root, peer, _ = tr.stores
    outer = tr.root / "outer"
    bare = outer / "outer.git"

    def git(directory, *args):
        return subprocess.check_output(["git", "--no-lazy-fetch", "-c", "core.hooksPath=/dev/null", *args],
                                       cwd=directory, env=tr.env, stderr=subprocess.DEVNULL).strip()

    def count():
        return int(git(bare, "rev-list", "--count", "refs/heads/main"))

    def accept(i, label, keys=False):
        a = tr.stores[i]
        if not keys:
            (a / (label + ".md")).write_text(note(label))
        tr.cli(i, "add", "-s", a, "add", "--all")
        flags = ["--key-home", tr.homes[i]] if keys else []
        tr.cli(i, "accept", "-s", a, "commit", "--no-sync", "-m", label, *flags, private=keys)

    def queue(i, state, commits, reason=None):
        value = tr.enc(i, "status", "--queue")["queue"]
        expected = dict(state=state, commits=commits)
        if reason:
            expected["reason"] = reason
        assert value == expected, (value, expected)

    def refused(i):
        try:
            tr.enc(i, "sync", "--drain")
        except RuntimeError as err:
            assert str(err) == "sync/conflict", err
        else:
            raise AssertionError("unexpected data-only authorization")

    # An empty queue is offline. The sender and the receiver are separate
    # processes and a missing remote must not consume any work.
    away = tr.root / "disconnected"
    outer.rename(away)
    try:
        queue(0, "empty", 0)
        assert tr.enc(0, "sync", "--drain")["state"] == "idle"
        assert tr.enc(0, "sync", "--watch", "1s")["batches"] == 0
        for n in range(3):
            accept(0, "offline-" + str(n))
        queue(0, "ready", 3)
        try:
            tr.enc(0, "sync", "--drain")
        except RuntimeError:
            pass
        else:
            raise AssertionError("acknowledged disconnected publication")
        queue(0, "ready", 3)
    finally:
        away.rename(outer)
    assert count() == 1
    with ThreadPoolExecutor(max_workers=2) as pool:
        results = list(pool.map(lambda _: tr.enc(0, "sync", "--drain"), range(2)))
    assert sum(x["batches"] for x in results) == 1 and count() == 2, results
    assert {x["state"] for x in results} == {"idle", "drained"}
    queue(0, "empty", 0)
    print("Offline restart and simultaneous drains passed", flush=True)

    # A worker cannot publish an unaccepted draft. An accepted suffix on
    # a stale parent must integrate the other writer and replay its own work.
    draft = peer / "from-peer.md"
    draft.write_text(note("from-peer"))
    queue(1, "blocked", None, "draft")
    refused(1)
    assert draft.read_text() == note("from-peer") and count() == 2
    accept(1, "from-peer")
    assert tr.enc(1, "sync", "--drain")["state"] == "drained"
    tr.enc(0, "pull")
    assert git(root, "rev-parse", "HEAD") == git(peer, "rev-parse", "HEAD")
    assert count() == 3
    print("Divergent queue replay passed", flush=True)

    # A worker must release the home and checkout between scans.
    with ThreadPoolExecutor(max_workers=1) as pool:
        job = pool.submit(tr.enc, 0, "sync", "--watch", "15s")
        time.sleep(0.5)
        queue(0, "empty", 0)
        assert not job.done()
        accept(0, "watched")
        result = job.result()
    assert result["state"] == "drained" and result["batches"] == 1, result
    assert count() == 4
    print("Foreground watch passed", flush=True)

    # The effective root stays the same, but the declared paths change
    # and are then restored. Checking only the final tree would miss this.
    alias = root / ".engram" / "pubkeys" / "alias.pub"
    alias.write_bytes((tr.root / "0.pub").read_bytes())
    accept(0, "alias", True)
    queue(0, "blocked", 1, "keys")
    refused(0)
    alias.unlink()
    accept(0, "restore", True)
    queue(0, "blocked", 2, "keys")
    refused(0)
    assert count() == 4
    accept(1, "ordinary")
    tr.enc(0, "push")
    assert count() == 5
    before = git(peer, "rev-parse", "HEAD")
    refused(1)
    queue(1, "blocked", None, "checkpoint")
    assert git(peer, "rev-parse", "HEAD") == before and count() == 5
    # Even an explicit reconciliation pull cannot authorize an automated
    # retry over the intervening key edits. The trial reviews them here.
    try:
        tr.integrate_winner(1, [])
    except RuntimeError as err:
        assert str(err) == "retry/keys", err
    else:
        raise AssertionError("missed the reverted declaration")
    assert count() == 5
    queue(1, "ready", 1)
    assert tr.enc(1, "sync", "--drain")["state"] == "drained"
    assert count() == 6

    # After an ordinary competing change the same helper must integrate
    # the winner without recreating or publishing the waiting note.
    accept(0, "still-queued")
    tr.integrate_winner(0, [])
    assert count() == 6 and (root / "ordinary.md").read_text() == note("ordinary")
    queue(0, "ready", 1)
    assert tr.enc(0, "sync", "--drain")["state"] == "drained"
    assert count() == 7
    print("Explicit winner integration and key history checks passed", flush=True)

    fresh = tr.stores[2]
    tr.enc(2, "clone", *tr.access, "--to", fresh)
    tr.cli(2, "check", "-s", fresh, "check", "--history")
    git(fresh, "fsck", "--strict")
    for marker in ["offline-0", "offline-1", "offline-2", "from-peer", "watched", "ordinary", "still-queued"]:
        name = marker + ".md"
        assert (fresh / name).read_text() == note(marker)
        assert len(git(fresh, "log", "--format=%H", "--", name).splitlines()) == 1
    print("Transient local and remote key edits and fresh history passed", flush=True)


if __name__ == "__main__":
    main()
