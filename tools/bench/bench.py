#!/usr/bin/env python3
"""Measure Engram binaries on disposable local histories. See README.md."""

import argparse
from collections import Counter
import fcntl
import hashlib
import json
import os
from pathlib import Path
import platform
import shlex
import shutil
import subprocess
import sys
import tempfile
import time

from report import report

SCHEMA = Path(__file__).resolve().parents[2] / "schemas/note.md"
MIB = 1024 * 1024
MAIN = "refs/heads/main"


def require(condition, detail):
    if not condition:
        raise RuntimeError(detail)


def environment(root):
    # No inherited controller, Git repository, signing, transport or credential settings.
    home = root / "home"
    home.mkdir()
    path = os.pathsep.join(p for p in os.get_exec_path() if os.path.isabs(p))
    return dict(PATH=path, HOME=str(home), XDG_CONFIG_HOME=str(home / "config"),
                TMPDIR=str(root), LC_ALL="C", TZ="UTC", GIT_CONFIG_GLOBAL=os.devnull,
                GIT_CONFIG_NOSYSTEM="1", GIT_TERMINAL_PROMPT="0", GIT_ALLOW_PROTOCOL="file",
                GIT_AUTHOR_NAME="Bench", GIT_COMMITTER_NAME="Bench",
                GIT_AUTHOR_EMAIL="bench@example.test", GIT_COMMITTER_EMAIL="bench@example.test",
                GIT_AUTHOR_DATE="1710100000 +0000", GIT_COMMITTER_DATE="1710100000 +0000")


def git(repo, *args, data=None):
    return subprocess.check_output(["git", *args], cwd=repo, input=data).decode().strip()


def seed(repo, commits, notes=10, asset=False):
    repo.mkdir()
    git(repo, "init", "-q", "-b", "main", "--object-format=sha1")
    files = {
        ".engram/root.yaml": b"engram: 1\n",
        ".engram/schemas/note@v1.md": SCHEMA.read_bytes(),
        "README.md": (b"---\ndescription: Notes\ncatalog: dirs\n---\n# Notes\n\n"
                      b"<!-- engram:catalog -->\n<!-- /engram:catalog -->\n"),
    }

    def note(i, step):
        return (f"---\ntype: note@v1\ndescription: Note {i}\n---\n"
                f"# Note {i}\n\nObservation {step}.\n").encode()

    files.update({f"n{i:04}.md": note(i, 0) for i in range(notes)})
    if asset:
        files["attachment.bin"] = bytes(range(256)) * (MIB // 256)
    stream = bytearray()
    for step in range(commits):
        stream.extend(f"commit {MAIN}\ncommitter Bench <bench@example.test> "
                      f"{1710000000 + step} +0000\ndata 5\nTest\n".encode())
        for name, body in (files if not step else {"n0000.md": note(0, step)}).items():
            stream.extend(f"M 100644 inline {name}\ndata {len(body)}\n".encode() + body + b"\n")
        stream.extend(b"\n")
    git(repo, "fast-import", "--quiet", data=stream)
    git(repo, "restore", "--source=HEAD", "--staged", "--worktree", ".")
    require(int(git(repo, "rev-list", "--count", "HEAD")) == commits, "bad fixture history")


def instrument(directory, trace, peer):
    # Embed paths: some CLI operations deliberately filter the subprocess environment.
    real = shlex.quote(shutil.which("git"))
    script = "#!/bin/sh\nset -eu\n"
    if peer:
        script += f"""case " $* " in
  *" push --porcelain "*)
    if mkdir {shlex.quote(str(directory / 'raced'))} 2>/dev/null; then
      (unset GIT_TRACE_PACKET; {real} -C {shlex.quote(str(peer))} push -q origin main </dev/null)
    fi ;;
esac
"""
    if trace:
        script += f"export GIT_TRACE2_EVENT={shlex.quote(str(trace))}\n"
    shim = directory / "git"
    shim.write_text(script + f'exec {real} "$@"\n')
    shim.chmod(0o700)
    return dict(os.environ, PATH=str(directory) + os.pathsep + os.environ["PATH"])


def git_profile(trace):
    # Exclude nested helpers (upload-pack, index-pack, ...). Trace2 time is
    # process lifetime, which can include waiting for input from Engram.
    commands, seconds = Counter(), Counter()
    active = {}
    with trace.open() as events:
        for line in events:
            event = json.loads(line)
            sid = event["sid"]
            if "/" in sid:
                continue
            if event["event"] == "start":
                args = event["argv"][1:]
                while args and args[0].startswith("-"):
                    args = args[2 if args[0] in ("-c", "-C") else 1:]
                name = args[0] if args else "other"
                active[sid] = name
                commands[name] += 1
            if event["event"] == "exit" and sid in active:
                seconds[active.pop(sid)] += event["t_abs"]
    require(commands, "Git tracing did not capture any processes")
    return dict(total=sum(commands.values()), commands=commands, seconds=seconds)


def invoke(binary, repo, *args, profile=False, peer=None, expected=0):
    command = [binary, "--format", "json"]
    if repo:
        command.extend(["--store", repo])
    command.extend(args)
    with tempfile.TemporaryDirectory() as work, tempfile.TemporaryFile() as out, \
            tempfile.TemporaryFile() as err:
        directory = Path(work)
        trace = directory / "events" if profile else None
        env = instrument(directory, trace, peer) if profile or peer else None
        start = time.perf_counter()
        with subprocess.Popen(command, cwd=work, env=env, stdin=subprocess.DEVNULL,
                              stdout=out, stderr=err) as proc:
            _, status, usage = os.wait4(proc.pid, 0)
            elapsed = time.perf_counter() - start
            proc.returncode = os.waitstatus_to_exitcode(status)
        out.seek(0)
        err.seek(0)
        stdout, stderr = out.read(), err.read()
        require(proc.returncode == expected and not stderr,
                (args, proc.returncode, stdout[-1500:], stderr[-1500:]))
        response = json.loads(stdout)
        require(response["exit_status"] == expected and response["command"] == args[0]
                and response["outcome"] == ("error" if expected else "ok"), response)
        require(not peer or (directory / "raced").exists(), "first push was not intercepted")
        rss = usage.ru_maxrss / (MIB if sys.platform == "darwin" else 1024)
        result = dict(response=response, seconds=elapsed, peak_mib=rss)
        if profile:
            result["git"] = git_profile(trace)
        return result


def head(repo, revision="HEAD"):
    return git(repo, "rev-parse", "--verify", revision)


def verify(repo, parent, filename):
    require(git(repo, "symbolic-ref", "HEAD") == MAIN and
            git(repo, "show", "-s", "--format=%P", "HEAD") == parent and
            git(repo, "diff", "--name-status", parent, "HEAD") == "A\t" + filename and
            not git(repo, "status", "--porcelain"), f"unexpected checkout or delta in {repo}")


def writes(binary, source, root, profile, record):
    remote, local = root / "base.git", root / "local"
    git(root, "clone", "-q", "--bare", source.as_uri(), remote)
    invoke(binary, None, "clone", remote.as_uri(), str(local))
    git(local, "config", "user.name", "Bench")
    git(local, "config", "user.email", "bench@example.test")
    base = head(source)
    require(head(local) == base, "wrong initial commit")

    steps = {}
    for args in [("new", "note@v1", "added.md", "--description", "New note"),
                 ("add", "added.md"), ("commit", "--no-sync", "-m", "Record new observation")]:
        steps[args[0]] = invoke(binary, local, *args, profile=profile)
    accepted = head(local)
    commit = steps["commit"]["response"]["result"]
    require(commit["created"] and commit["commit"] == accepted and commit["sync"] is None
            and head(remote) == base, commit)
    verify(local, base, "added.md")
    record("local", steps, local, remote, {accepted: "<accepted>"})

    # Copy the same post-acceptance checkout for each path. No sync state,
    # grant or remote ref from a previous path can affect the next one.
    peer = root / "peer"
    git(root, "clone", "-q", remote.as_uri(), peer)
    (peer / "peer.md").write_bytes(b"---\ntype: note@v1\ndescription: Peer observation\n---\n# Peer\n")
    git(peer, "add", "peer.md")
    git(peer, "commit", "-q", "-m", "Peer observation")
    other = head(peer)
    verify(peer, base, "peer.md")

    for name in ("sync", "replay", "race", "pull-push"):
        store, target = root / name, root / (name + ".git")
        shutil.copytree(local, store)
        shutil.copytree(remote, target)
        for repo in (store, peer):
            git(repo, "remote", "set-url", "origin", target.as_uri())
        if name in ("replay", "pull-push"):
            git(peer, "push", "-q", "origin", "main")
        if name == "pull-push":
            steps = {cmd: invoke(binary, store, cmd, "origin", "main", profile=profile)
                     for cmd in ("pull", "push")}
            pull = steps["pull"]["response"]["result"]
            push = steps["push"]["response"]["result"]
            require(pull["state"] == "replayed" and pull["replayed"] == 1
                    and pull["before"]["commit"] == accepted and push["state"] == "pushed"
                    and push["before"] == other
                    and pull["after"]["commit"] == push["after"] == head(target), steps)
        else:
            steps = {"sync": invoke(binary, store, "sync", "origin", "main", "--max-attempts", "3",
                                    profile=profile, peer=peer if name == "race" else None)}
            res = steps["sync"]["response"]["result"]
            require(res["state"] == "synced" and res["published"] == 1
                    and res["attempts"] == (2 if name == "race" else 1)
                    and res["replayed"] == (0 if name == "sync" else 1)
                    and res["before"]["commit"] == accepted
                    and res["remote_before"] == (other if name == "replay" else base)
                    and res["after"]["commit"] == res["remote_after"] == head(target), res)
        final = head(store)
        verify(store, base if name == "sync" else other, "added.md")
        require(final == head(target) and (name != "sync" or final == accepted)
                and head(store, "HEAD:added.md") == head(local, "HEAD:added.md"), name)
        ids = {accepted: "<accepted>"}
        if final != accepted:
            ids[final] = "<replayed>"
        record(name, steps, store, target, ids)
        if name == "pull-push":
            audit = invoke(binary, store, "check", "--history", profile=profile)
            record("final-audit", {"check": audit}, store, target, ids)

    lock = local / ".git/engram/sync/operation.lock"
    with lock.open("w") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX)
        stopped = invoke(binary, local, "sync", "origin", "main", "--lock-timeout", "200ms",
                         profile=profile, expected=2)
    require(stopped["response"]["error"]["reason"] == "lock-busy"
            and head(remote) == base and head(local) == accepted, stopped)
    record("lock-timeout", {"sync": stopped}, local, remote, {accepted: "<accepted>"})


def run(args, root):
    binaries = [binary.resolve(strict=True) for binary in args.binary]
    env = environment(root)
    os.environ.clear()
    os.environ.update(env)
    args.output.mkdir()
    depth = 1 if args.smoke else 30
    samples = 1 if args.smoke else args.samples
    fixtures = {}
    depths = [1] if args.smoke else [1, 10, depth]
    sizes = [(10, n, asset) for n in depths for asset in (False, True)]
    for notes, commits, asset in sizes + [(50, 1, False)]:
        path = root / f"{notes}n-{commits}c{'-asset' if asset else ''}"
        seed(path, commits, notes, asset)
        fixtures[path.name] = head(path)
    labels = dict(zip(("baseline", "candidate"), binaries))
    metadata = dict(platform=platform.platform(), python=platform.python_version(), samples=samples,
                    fixtures=fixtures, attachment_bytes=MIB, write_depth=depth, binaries={})
    for label, binary in labels.items():
        metadata["binaries"][label] = dict(
            path=str(binary), sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
            version=invoke(binary, None, "version")["response"])
    (args.output / "environment.json").write_text(json.dumps(metadata, indent=2) + "\n")

    with (args.output / "samples.jsonl").open("x") as log:
        for index in range(samples + 1):
            profile = index == samples
            sample = "profile" if profile else index + 1
            for label in (reversed(labels) if index % 2 else labels):
                binary = labels[label]

                def record(name, steps, store, remote=None, ids=None):
                    row = dict(binary=label, sample=sample, case=name, steps=steps,
                               tree=head(store, "HEAD^{tree}"), ids=ids or {},
                               remote_tree=head(remote, "HEAD^{tree}") if remote else None)
                    print(json.dumps(row), file=log, flush=True)
                    print(label, sample, name, *(f"{k}={v['seconds']:.3f}s" for k, v in steps.items()),
                          flush=True)

                for fixture, oid in fixtures.items():
                    repo = root / fixture
                    modes = ["history"] if fixture.endswith("-asset") else ["accepted", "history"]
                    for mode in modes:
                        step = invoke(binary, repo, "check", "--" + mode, profile=profile)
                        require(head(repo) == oid and not git(repo, "status", "--porcelain"), fixture)
                        record(f"{mode}-{fixture}", {"check": step}, repo)
                with tempfile.TemporaryDirectory(dir=root) as work:
                    writes(binary, root / f"10n-{depth}c", Path(work), profile, record)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", nargs="+", type=Path, help="baseline and optionally candidate")
    parser.add_argument("--output", type=Path, required=True, help="new directory for results")
    parser.add_argument("--samples", type=int, default=5, help="timed repetitions per case (default 5)")
    parser.add_argument("--smoke", action="store_true", help="one short run and profile for harness testing")
    args = parser.parse_args()
    if len(args.binary) > 2 or args.samples < 1:
        parser.error("supply one or two binaries and a positive sample count")
    if sys.platform not in ("darwin", "linux"):
        parser.error("peak RSS measurement requires macOS or Linux")
    with tempfile.TemporaryDirectory(prefix="engram-bench-") as directory:
        run(args, Path(directory).resolve())
    return report(args.output, save=True)


if __name__ == "__main__":
    sys.exit(main())
