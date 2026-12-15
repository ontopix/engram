#!/usr/bin/env python3
"""Exercise a history larger than the per-transfer object and byte budgets."""
import argparse
import os
from pathlib import Path
import resource
import runpy
import subprocess
import tempfile
import time
from types import SimpleNamespace


def main():
    if not __debug__:
        raise SystemExit("run without -O")
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("binary", type=Path)
    p.add_argument("--rounds", type=int, choices=range(3, 10))
    p.add_argument("--size", type=int, choices=(2560, 4096))
    p.add_argument("--journal", action="store_true", help="two days of 1,000 accepted appends each")
    args = p.parse_args()
    if args.journal and (args.rounds or args.size):
        p.error("--journal uses a fixed two-day workload")
    binary = args.binary.resolve(strict=True)
    lib = runpy.run_path(str(Path(__file__).with_name("load.py")))
    opts = SimpleNamespace(agents=2, github=None, binary=binary, shared=False)
    with tempfile.TemporaryDirectory(prefix="engram-history-", dir=Path("/tmp").resolve()) as tmp:
        tr = lib["Trial"](Path(tmp), opts)
        tr.setup()
        exercise(tr, 2 if args.journal else args.rounds or 3, args.size or 2560, args.journal)
    print("PASS segmented history", flush=True)


def exercise(tr, rounds, size, journal):
    steps = 1000 if journal else 40
    a, b, fresh = tr.stores
    env = dict(tr.env, GIT_AUTHOR_NAME="A", GIT_AUTHOR_EMAIL="a@example.invalid")

    def git(repo, *args, data=b""):
        cmd = ["git", "--no-lazy-fetch", "--no-replace-objects", "-c", "core.hooksPath=/dev/null",
               "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "protocol.allow=never", *args]
        return subprocess.check_output(cmd, cwd=repo, input=data, stderr=subprocess.PIPE, env=env, timeout=600)

    def advance(repo, batch):
        # Create synthetic versions only in the dedicated test fixture.
        # The real CLI must verify every transition before publishing.
        old = git(repo, "rev-parse", "HEAD").strip()
        with tempfile.TemporaryDirectory(dir=tr.root) as scratch:
            git(scratch, "init", "--bare", "--template=", "-q")
            git(scratch, "index-pack", "--stdin", data=git(repo, "pack-objects", "--stdout",
                                                           "--revs", "--window=0", data=old + b"\n"))
            buf = bytearray()
            day = f"day-{batch:04d}.md".encode()
            log = bytearray(b"---\ntype: note@v1\ndescription: Synthetic day.\n---\n# Log\n")
            for step in range(steps):
                buf.extend(b"commit refs/heads/load\ncommitter A <a@example.invalid> 1700000000 +0000\ndata 4\nstep\n")
                if step == 0:
                    buf.extend(b"from " + old + b"\n")
                if journal:
                    log.extend((f"- source {batch * steps + step:012} ".ljust(191, "x") + "\n").encode())
                    buf.extend(b"M 100644 inline %s\ndata %d\n" % (day, len(log)))
                    buf.extend(log + b"\n")
                    continue
                for index in range(560):
                    tag = b"fixture-%08d/%04d/%04d" % (batch, step, index)
                    body = tag.ljust(size - 1, b"x") + b"\n"
                    buf.extend(b"M 100644 inline churn-%04d.txt\ndata %d\n" % (index, len(body)))
                    buf.extend(body + b"\n")
            git(scratch, "fast-import", "--quiet", data=buf)
            tip = git(scratch, "rev-parse", "refs/heads/load").strip()
            pack = git(scratch, "pack-objects", "--stdout", "--window=0", "--revs", data=tip + b"\n^" + old + b"\n")
            git(repo, "index-pack", "--stdin", "--no-rev-index", data=pack)
            git(repo, "update-ref", "refs/heads/main", tip, old)
            git(repo, "read-tree", "--reset", "-u", tip)

    def inventory(repo):
        ids = git(repo, "rev-list", "--objects", "--no-object-names", "HEAD")
        sizes = git(repo, "cat-file", "--batch-check=%(objectsize)", data=ids)
        return len(ids.splitlines()), sum(map(int, sizes.splitlines()))

    def enc(i, action, *options):
        then = time.monotonic()
        result = tr.enc(i, action, *options)
        print(action, i, result["state"], "%.2fs" % (time.monotonic() - then), flush=True)
        return result

    for j in range(rounds):
        advance(a, j)
        count, total = inventory(a)
        print("range", j + 1, "objects", count, "expanded bytes", total, flush=True)
        q = enc(0, "status", "--queue")["queue"]
        assert q == {"state": "ready", "commits": steps}, q
        assert enc(0, "push")["state"] == "published"
    assert (journal or count > 65536) and total > 128 << 20
    # Catch up in one operation on a writer that missed every range.
    assert enc(1, "pull")["state"] == "integrated"
    assert inventory(b) == inventory(a)
    tr.accept(dict(agent=1, marker="after-growth", calls=[]))
    archive = tr.root / "tail.enc"
    saved = enc(1, "backup", "--out", archive, "--pending")
    assert saved["pending_commits"] == 1
    assert enc(1, "sync", "--drain")["state"] == "drained"
    assert enc(1, "sync")["state"] == "up-to-date"
    assert enc(0, "pull")["state"] == "integrated"
    assert enc(2, "clone", *tr.access, "--to", fresh)["state"] == "cloned"
    review = tr.root / "review"
    enc(1, "restore", "--in", archive, "--pending", "--to", review,
        "--expect-backup", saved["backup_sha256"])
    for repo in (a, b, fresh, review):
        git(repo, "fsck", "--strict", "--full")
        assert not git(repo, "status", "--porcelain")
        assert not git(repo, "remote")
        assert git(repo, "rev-list", "--objects", "HEAD") == git(a, "rev-list", "--objects", "HEAD")
        assert git(repo, "ls-files", "-s") == git(a, "ls-files", "-s")
        if journal:
            assert git(repo, "show", "HEAD~1:day-0001.md").count(b"- source ") == steps
        else:
            assert git(repo, "show", "HEAD~1:churn-0000.txt").startswith(b"fixture-")
        for path in (a / "after-growth.md", a / ("day-0001.md" if journal else "churn-0559.txt")):
            assert path.read_bytes() == (repo / path.name).read_bytes()
    print("fresh clone and isolated review agree", inventory(fresh), flush=True)
    payload = git(tr.root / "outer/outer.git", "cat-file", "--batch-all-objects", "--batch")
    for marker in (b"day-0001.md", b"- source 000000000001 ", b"churn-0559", b"fixture-00000000", b"after-growth", *tr.keys):
        assert marker not in payload
    print("max process RSS (platform units)", resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss, flush=True)


if __name__ == "__main__":
    main()
