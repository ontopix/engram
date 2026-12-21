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
    p.add_argument("--offline", action="store_true", help="queue every range before backing up and draining")
    p.add_argument("--transient", action="store_true", help="require refusal of an unsafe subtree boundary")
    args = p.parse_args()
    if args.transient and not (args.offline and args.journal):
        p.error("--transient requires --offline --journal")
    if args.journal and (args.rounds or args.size):
        p.error("--journal uses a fixed two-day workload")
    binary = args.binary.resolve(strict=True)
    lib = runpy.run_path(str(Path(__file__).with_name("load.py")))
    opts = SimpleNamespace(agents=2, github=None, binary=binary, shared=False)
    with tempfile.TemporaryDirectory(prefix="engram-history-", dir=Path("/tmp").resolve()) as tmp:
        tr = lib["Trial"](Path(tmp), opts)
        tr.setup()
        exercise(tr, 2 if args.journal else args.rounds or 3, args.size or 2560, args.journal,
                 args.offline, args.transient)
    print("PASS segmented history", flush=True)


def exercise(tr, rounds, size, journal, offline=False, transient=False):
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
                    if transient:
                        body = b"unpublished\n" if batch == 0 else b"original\n"
                        buf.extend(b"M 100644 inline notes/content.txt\ndata %d\n" % len(body))
                        buf.extend(body + b"\n")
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

    outer, away = tr.root / "outer", tr.root / "disconnected"
    if transient:
        # A fourth identity sees published notes/ snapshots only. The first
        # day changes this subtree and the second restores its original bytes.
        tr.homes.append(tr.root / "extra")
        tr.keys.append(tr.root / "keys" / "extra.key")
        pub = tr.root / "extra.pub"
        tr.identity(3, pub)
        d = a / "notes"
        (d / ".engram/pubkeys").mkdir(parents=True)
        (d / ".engram/pubkeys/extra.pub").write_bytes(pub.read_bytes())
        (d / "README.md").write_text("---\ndescription: Synthetic subset.\ncatalog: none\n---\n# Notes\n")
        (d / "content.txt").write_bytes(b"original\n")
        tr.cli(0, "add", "-s", a, "add", "--all")
        tr.cli(0, "commit", "-s", a, "commit", "--no-sync", "-m", "Share subset",
               "--private-key", tr.keys[0])
        assert enc(0, "push")["state"] == "published"
    if offline:
        outer.rename(away)
    for j in range(rounds):
        advance(a, j)
        count, total = inventory(a)
        print("range", j + 1, "objects", count, "expanded bytes", total, flush=True)
        q = enc(0, "status", "--queue")["queue"]
        assert q == {"state": "ready", "commits": steps * (j + 1 if offline else 1)}, q
        if not offline:
            assert enc(0, "push")["state"] == "published"
    assert (journal or count > 65536) and total > 128 << 20
    if offline:
        head = git(a, "rev-parse", "HEAD")
        try:
            # Without a key a marked checkout refuses; it never falls back.
            tr.cli(0, "plain", "-s", a, "push")
        except RuntimeError as err:
            assert str(err) == "plain/trust", err
        else:
            raise AssertionError("ordinary push was permitted")
        archive = tr.root / "offline.enc"
        saved = enc(0, "backup", "--out", archive, "--pending")
        assert saved["pending_commits"] == steps * rounds
        away.rename(outer)
        remote = outer / "outer.git"

        def changes():
            return int(git(remote, "rev-list", "--count", "refs/heads/main"))

        start = changes()
        try:
            tr.enc(0, "push")
        except RuntimeError as err:
            assert str(err) == "push/capability", err
        else:
            raise AssertionError("one-shot push exceeded a single transfer")
        assert changes() == start
        if transient:
            before = git(remote, "rev-parse", "refs/heads/main")
            try:
                tr.enc(0, "sync", "--drain")
            except RuntimeError as err:
                assert str(err) == "sync/capability", err
            else:
                raise AssertionError("published an intermediate subtree")
            assert git(remote, "rev-parse", "refs/heads/main") == before
            assert git(a, "rev-parse", "HEAD") == head
            assert enc(0, "status", "--queue")["queue"] == q
            export = tr.root / "reader"
            enc(3, "export", export, *tr.access, "--path", "notes")
            assert (export / "content.txt").read_bytes() == b"original\n"
            print("transient subtree withheld, queue preserved", flush=True)
            return
        result = enc(0, "sync", "--drain")
        assert result["state"] == "drained" and result["batches"] == changes() - start > 1
        assert enc(0, "sync", "--drain")["state"] == "idle"
        assert git(a, "rev-parse", "HEAD") == head
        print("offline commits", saved["pending_commits"], "publications", result["batches"], flush=True)
        outer.rename(away)
        review = tr.root / "offline-review"
        restored = enc(0, "restore", "--in", archive, "--pending", "--to", review,
                       "--expect-backup", saved["backup_sha256"])
        assert restored["pending_commits"] == saved["pending_commits"]
        assert git(review, "rev-parse", "HEAD") == head
        assert git(review, "rev-list", "--objects", "HEAD") == git(a, "rev-list", "--objects", "HEAD")
        assert git(review, "ls-files", "-s") == git(a, "ls-files", "-s")
        assert not git(review, "remote") and not git(review, "status", "--porcelain")
        git(review, "fsck", "--strict", "--full")
        away.rename(outer)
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
    assert enc(2, "clone", fresh, *tr.access)["state"] == "cloned"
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
    for marker in (b"day-0001.md", b"- source 000000000001 ", b"churn-0559", b"fixture-00000000", b"after-growth",
                   *tr.secrets()):
        assert marker not in payload
    print("max process RSS (platform units)", resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss, flush=True)


if __name__ == "__main__":
    main()
