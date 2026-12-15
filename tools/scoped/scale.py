#!/usr/bin/env python3
"""Exercise scoped transport on a disposable, offline, long Git history."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import resource
import subprocess
import tempfile
import time


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def exercise(root, binary, count, writers, extra_files, churn_files=0):
    env = dict(PATH="/usr/bin:/bin", HOME=str(root), TMPDIR=str(root),
               XDG_CONFIG_HOME=str(root / "config"), XDG_DATA_HOME=str(root / "data"),
               GIT_CONFIG_NOSYSTEM="1", GIT_ALLOW_PROTOCOL="file", GIT_TERMINAL_PROMPT="0", LC_ALL="C")
    for name in ("ENGRAM_AGE_DIR", "ENGRAM_ED25519_HELPER", "ENGRAM_ED25519_SHA256"):
        env[name] = os.environ[name]
    helper = Path(env["ENGRAM_ED25519_HELPER"])
    require(hashlib.sha256(helper.read_bytes()).hexdigest() == env["ENGRAM_ED25519_SHA256"], "helper digest")
    (root / ".gitconfig").write_text("[user]\n name = A\n email = a@example.invalid\n[commit]\n gpgsign = false\n")
    keys = {actor: os.urandom(32) for actor in "abcd"}

    def process(cmd, data=b"", cwd=root):
        return subprocess.run(cmd, input=data, cwd=cwd, env=env, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, timeout=720)

    def git(repo, *args, data=b""):
        p = process(["git", "--no-lazy-fetch", "-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0",
                     *args], data, repo)
        require(p.returncode == 0, "git " + args[0])
        return p.stdout

    def cli(*args, actor=None, error=None):
        start = time.monotonic()
        p = process([binary, "--format", "json", *args], keys[actor] if actor else b"")
        obj = json.loads(p.stdout)
        kind = (obj.get("error") or {}).get("kind")
        state = obj["result"].get("state")
        print(obj["command"], actor or "-", state or kind or obj["outcome"],
              "%.2fs" % (time.monotonic() - start), flush=True)
        if error == "race":
            require((p.returncode, kind) in [(0, None), (2, "conflict")], "writer race failed")
            return state
        require(p.returncode == (2 if error else 0) and kind == error, "unexpected CLI outcome")
        require(not obj["result"].get("recovery_required"), "pending obligation")
        return obj["result"]

    def enc(actor, action, *args, **kw):
        return cli("encrypted", action, "--home", root / actor, *args, actor=actor, **kw)

    a, b, d, remote = [root / n for n in ("alpha", "beta", "delta", "outer")]
    ref = "refs/heads/main"
    for actor in keys:
        (root / actor).mkdir(0o700)
        enc(actor, "identity", "--out", root / (actor + ".pub"))
    a.mkdir(0o700)
    remote.mkdir(0o700)
    cli("init", a)
    for who, scope in [("a", a), ("b", a), ("c", a / "notes")]:
        pub = scope / ".engram/pubkeys"
        pub.mkdir(parents=True, exist_ok=True)
        (pub / (who + ".pub")).write_bytes((root / (who + ".pub")).read_bytes())
    (a / "notes/README.md").write_text('---\ndescription: "Synthetic attachment."\n---\n# Notes\n\n'
                                       '<!-- engram:catalog -->\n<!-- /engram:catalog -->\n')
    for n in range(extra_files):
        (a / "notes" / ("file-%04d.bin" % n)).write_bytes(os.urandom(1024))
    attachment = os.urandom(4_883_735 - 1024 * extra_files)
    (a / "notes/static.bin").write_bytes(attachment)
    cli("-s", a, "fmt")
    cli("-s", a, "add", "--all")
    cli("-s", a, "commit", "--no-sync", "-m", "Synthetic scope", "--key-home", root / "a", actor="a")

    def extend(repo, target):
        # Generate the fixture in a separate bare Git database. Only the
        # new closure enters the checkout. Keep large fixtures in one pack.
        current = int(git(repo, "rev-list", "--count", "HEAD"))
        require(target > current, "count")
        old = git(repo, "rev-parse", "HEAD").strip()
        with tempfile.TemporaryDirectory(dir=root) as scratch:
            git(scratch, "init", "--bare", "--template=", "-q")
            git(scratch, "unpack-objects", "-q",
                data=git(repo, "pack-objects", "--stdout", "--revs", data=old + b"\n"))
            payload = bytearray()
            for n in range(current + 1, target + 1):
                payload.extend(b"commit refs/heads/load\ncommitter A <a@example.invalid> 1700000000 +0000\ndata 4\nstep\n")
                if n == current + 1:
                    payload.extend(b"from " + old + b"\n")
                payload.extend(b"M 100644 inline progress.txt\ndata 9\n%08d\n\n" % n)
                for index in range(churn_files):
                    value = b"%08d/%04d\n" % (n, index)
                    payload.extend(b"M 100644 inline churn-%04d.txt\ndata %d\n" % (index, len(value)))
                    payload.extend(value + b"\n")
            git(scratch, "fast-import", "--quiet", data=payload)
            tip = git(scratch, "rev-parse", "refs/heads/load").strip()
            pack = git(scratch, "pack-objects", "--stdout", "--revs", data=tip + b"\n^" + old + b"\n")
            if churn_files:
                git(repo, "index-pack", "--stdin", "--no-rev-index", data=pack)
            else:
                git(repo, "unpack-objects", "-q", data=pack)
            git(repo, "update-ref", ref, tip, old)
            git(repo, "read-tree", "--reset", "-u", "HEAD")
        require(int(git(repo, "rev-list", "--count", "HEAD")) == target, "fixture history")
        print("inner commits", target, flush=True)

    def inventory():
        raw = git(remote / "outer.git", "cat-file", "--batch-all-objects", "--batch")
        require(attachment[:64] not in raw and b"progress.txt" not in raw, "cleartext in transport")
        return len(raw)

    extend(a, count)
    objects = git(a, "rev-list", "--objects", "--no-object-names", "HEAD").splitlines()
    print("verified source object count", len(objects), flush=True)
    pin = enc("a", "push", "--store", a, "--remote", remote, "--ref", ref, "--new-empty")["pin"]
    initial = inventory()
    access = ["--remote", remote, "--ref", ref, "--pin", pin, "--root-key", root / "a.pub"]
    enc("b", "clone", *access, "--to", b, "--name", "B", "--email", "b@example.invalid")
    require(git(b, "rev-parse", "HEAD") == git(a, "rev-parse", "HEAD"), "clone history")
    if churn_files:
        require(git(b, "rev-list", "--objects", "--no-object-names", "HEAD").splitlines() == objects,
                "restored closure differs")
        git(b, "fsck", "--full", "--strict")
        packs = list((b / ".git/objects/pack").glob("*.pack"))
        print("restored packs", len(packs), flush=True)
        require(packs and not list((b / ".git/objects").glob("??/*")), "expected compact checkout")
    extend(b, count + 1)
    if churn_files:
        enc("b", "backup", "--out", root / "writer.enc")
        saved = enc("b", "backup", "--pending", "--out", root / "unpublished.enc")
        require(saved["pending_commits"] == 1, "unexpected pending count")
    final = enc("b", "push")["pin"]
    require(final != pin, "no advance")
    growth = inventory() - initial
    print("outer growth", growth, flush=True)
    require(0 < growth < 65536, "unchanged scope retransmitted")
    enc("a", "pull")
    enc("a", "sync")
    enc("c", "export", *access, "--path", "notes", "--to", root / "limited")
    require((root / "limited/static.bin").read_bytes() == attachment, "scope mismatch")
    enc("d", "clone", *access, "--to", d, error="trust")
    require(not d.exists(), "unauthorized output")
    for repo in [a, b]:
        git(repo, "fsck", "--strict", "--full", "--no-reflogs")
        require((repo / "notes/static.bin").read_bytes() == attachment, "changed attachment")
        require(git(repo, "status", "--porcelain") == b"", "dirty clone")
    require(git(a, "rev-parse", "HEAD") == git(b, "rev-parse", "HEAD"), "different tips")
    if churn_files:
        # A backup can contain work that reached the destination later.
        # Neither restoration nor a review of that work should republish it.
        keys["fresh"] = keys["b"]
        (root / "fresh").mkdir(0o700)
        fresh, review = root / "recovered", root / "review"
        enc("fresh", "restore", "--in", root / "writer.enc")
        result = enc("fresh", "clone", *access, "--to", fresh)
        require(result["pin"] == final, "incomplete recovery")
        enc("fresh", "restore", "--pending", "--in", root / "unpublished.enc",
            "--expect-backup", saved["backup_sha256"], "--to", review)
        for directory in (fresh, review):
            require(git(directory, "rev-list", "--objects", "HEAD") ==
                    git(b, "rev-list", "--objects", "HEAD"), "wrong review history")
            git(directory, "fsck", "--full", "--strict")
        require(git(remote / "outer.git", "rev-parse", ref).decode().strip() == final,
                "unexpected publication during recovery")
    if writers:
        def accept(who, repo, message, membership=False):
            cli("-s", repo, "add", "--all")
            args = ["--key-home", root / who] if membership else []
            cli("-s", repo, "commit", "--no-sync", "-m", message, *args,
                actor=who if membership else None)

        # Both writers have independently accepted a change to the same parent.
        (a / "writer-a.txt").write_bytes(b"first\n")
        (b / "notes/writer-b.txt").write_bytes(b"second\n")
        with ThreadPoolExecutor(max_workers=2) as pool:
            jobs = [pool.submit(accept, who, repo, "Independent " + who)
                    for who, repo in [("a", a), ("b", b)]]
            for job in jobs:
                job.result()
            results = list(pool.map(lambda who: enc(who, "push", error="race"), "ab"))
        require(results.count("published") == 1, "expected one CAS winner")
        winner = "ab"[results.index("published")]
        loser = "b" if winner == "a" else "a"
        recovered = enc(loser, "recover")["state"]
        require(recovered in ("idle", "superseded"), "unsettled transfer")
        enc(loser, "sync")
        enc(winner, "pull")
        before = git(a, "rev-parse", "HEAD").strip()
        require(before == git(b, "rev-parse", "HEAD").strip(), "replay")
        require((a / "notes/writer-b.txt").read_bytes() == b"second\n" and
                (b / "writer-a.txt").read_bytes() == b"first\n", "lost edit")
        # Replace a root identity, delete an attachment and recover it from
        # the previous inner revision in a new, independently restored clone.
        (a / ".engram/pubkeys/b.pub").unlink()
        (a / ".engram/pubkeys/d.pub").write_bytes((root / "d.pub").read_bytes())
        (a / "notes/static.bin").unlink()
        accept("a", a, "Change membership and remove fixture", True)
        enc("a", "push")
        enc("b", "pull", error="trust")
        require(before == git(b, "rev-parse", "HEAD").strip(), "revoked writer advanced")
        enc("d", "clone", *access, "--to", d)
        require(not (d / "notes/static.bin").exists(), "unexpected latest attachment")
        require(git(d, "cat-file", "blob", before.decode() + ":notes/static.bin") == attachment,
                "historical attachment")
        require(git(a, "rev-parse", "HEAD") == git(d, "rev-parse", "HEAD"), "cold restore")
        for repo in [a, d]:
            git(repo, "fsck", "--full", "--strict", "--no-reflogs")
        enc("c", "export", *access, "--path", "notes", "--to", root / "latest")
        enc("c", "export", *access, "--path", "notes", "--revision", pin, "--to", root / "history")
        require(not (root / "latest/static.bin").exists() and
                (root / "history/static.bin").read_bytes() == attachment, "scope history")
        inventory()
    actual = int(git(a, "rev-list", "--count", "HEAD"))
    require(actual == count + (4 if writers else 1), "final history length")
    print("PASS", actual, "commits", flush=True)


if __name__ == "__main__":
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("--commits", type=int, default=28)
    parser.add_argument("--exercise-writers", action="store_true")
    parser.add_argument("--extra-files", type=int, default=0)
    parser.add_argument("--churn-files", type=int, default=0)
    args = parser.parse_args()
    require(0 <= args.churn_files <= 1000 and args.churn_files * args.commits <= 60000, "invalid churn")
    require(0 <= args.extra_files <= 1000, "invalid file count")
    require(3 <= args.commits <= 10000 and args.binary.is_absolute(), "invalid arguments")
    with tempfile.TemporaryDirectory(dir=Path("/tmp").resolve(), prefix="engram-scale-") as directory:
        exercise(Path(directory), args.binary, args.commits, args.exercise_writers, args.extra_files, args.churn_files)
