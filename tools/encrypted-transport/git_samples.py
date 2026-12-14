"""Generate disposable synthetic Git objects. No fetch, checkout or remote."""

from contextlib import contextmanager
import os
import subprocess
import tempfile

from primitives import Unavailable, digest, require
from verify import Frame


REF = "refs/heads/engram"
GIT = "/usr/bin/git"


@contextmanager
def repository(fmt):
    require(fmt in ("sha1", "sha256"), "git-format")
    with tempfile.TemporaryDirectory(prefix="draft2-") as home:
        env = dict(PATH="/usr/bin:/bin", HOME=home, TMPDIR=home, LC_ALL="C", TZ="UTC",
                   GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_ALLOW_PROTOCOL="", GIT_TERMINAL_PROMPT="0", GIT_NO_REPLACE_OBJECTS="1",
                   GIT_NO_LAZY_FETCH="1")

        def git(*args, data=b""):
            try:
                result = subprocess.run(
                    [GIT, "-c", "core.hooksPath=" + os.devnull, "-c", "pack.threads=1",
                     "-c", "pack.window=0", "-c", "pack.compression=0", *args],
                    input=data, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                    cwd=home, env=env, timeout=10, start_new_session=True)
            except (OSError, subprocess.TimeoutExpired):
                raise Unavailable("git-process") from None
            if result.returncode:
                raise Unavailable("git-command")
            return result.stdout

        git("init", "--bare", "--template=", "--object-format=" + fmt, ".")
        yield git


def blob(git, raw):
    return git("hash-object", "-w", "--stdin", data=raw).strip()


def frame(git, record, signature, payload, parent):
    entries = []
    parts = []
    for path, data in dict(payload, record=record, signature=signature).items():
        row = b"100644 blob " + blob(git, data) + b"\t" + path.split("/")[-1].encode() + b"\n"
        (parts if path.startswith("parts/") else entries).append(row)
    if parts:
        subtree = git("mktree", data=b"".join(parts)).strip()
        entries.append(b"040000 tree " + subtree + b"\tparts\n")
    root = git("mktree", data=b"".join(entries)).strip()
    who = b"Engram <transport@example.invalid> 946684800 +0000\n"
    parents = b"" if parent == "-" else b"parent " + parent.encode() + b"\n"
    raw = (b"tree " + root + b"\n" + parents + b"author " + who +
           b"committer " + who + b"\nEngram encrypted transport\n")
    oid = git("hash-object", "-t", "commit", "-w", "--stdin", data=raw).strip().decode()
    return Frame(record, signature, payload, raw, oid, digest(record + signature))


def ranges(fmt, tree_at=None):
    """I0..I5, I5..I6 and I6..I7. Compare every reachable ID and raw byte."""
    results = []
    with repository(fmt) as source, repository(fmt) as sink:
        previous = None
        base = None
        for i in range(8):
            if tree_at is None:
                body = f"# Synthetic revision {i}\n".encode()
                entry = b"100644 blob " + blob(source, body) + b"\tmemory.md\n"
                tree = source("mktree", data=entry)
            else:
                tree = tree_at(source, i)
            parents = b"parent " + previous if previous else b""
            person = b"Example <inner@example.invalid> 946684800 +0000\n"
            raw = (b"tree " + tree + parents + b"author " + person +
                   b"committer " + person + f"\nI{i}\n".encode())
            previous = source("hash-object", "-t", "commit", "-w", "--stdin", data=raw)
            if i < 5:
                continue
            tip = previous.strip().decode()
            source("update-ref", REF, tip)
            args = ["^" + base] if base else []
            bundle = source("bundle", "create", "--version=3", "-", REF, *args)
            sink("bundle", "unbundle", "-", data=bundle)
            reachable = source("rev-list", "--objects", "--no-object-names", tip).splitlines()
            inventory = sink("cat-file", "--batch-all-objects",
                             "--batch-check=%(objectname)").splitlines()
            require(set(inventory) == set(reachable), "git-closure")
            query = b"\n".join(sorted(reachable)) + b"\n"
            require(source("cat-file", "--batch", data=query) ==
                    sink("cat-file", "--batch", data=query), "git-objects")
            if base:
                sink("merge-base", "--is-ancestor", base, tip)
            results.append((base or "-", tip, bundle))
            base = tip
    return results
