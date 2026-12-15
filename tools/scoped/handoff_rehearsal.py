#!/usr/bin/env python3
"""Force competing updates and lost replies against local Git services only."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import resource
import runpy
import subprocess
import sys
import tempfile
import time
from types import SimpleNamespace


# Invoked instead of SSH only for the selected writer in the test build.
# The real receive-pack reads its own stdin. Delay its advertisement to
# let a competitor win, or discard a real success after another advance.
RELAY = r"""
from pathlib import Path
import subprocess, sys, time
directory = Path(sys.argv[1])
slot = directory / str(len(list(directory.glob('[0-9]*'))))
slot.mkdir()
mode = (directory / "mode").read_text()
def barrier():
    (slot / "arrived").touch()
    deadline = time.monotonic() + 50
    while not (slot / "continue").exists():
        if time.monotonic() > deadline:
            raise TimeoutError
        time.sleep(0.02)

with subprocess.Popen(sys.argv[2:], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as git:
    advert = bytearray()
    while True:
        header = git.stdout.read(4)
        n = int(header, 16)
        advert.extend(header)
        if n == 0:
            break
        advert.extend(git.stdout.read(n - 4))
    if mode == "compete":
        barrier()
    sys.stdout.buffer.write(advert)
    sys.stdout.buffer.flush()
    reply = git.stdout.read()
    git.wait()
    if b'unpack ok\n' in reply and b'ok refs/heads/main\n' in reply:
        (slot / "included").touch()
    elif b'ng refs/heads/main ' in reply:
        (slot / "rejected").touch()
    if mode == "drop":
        barrier()
    else:
        sys.stdout.buffer.write(reply)
        sys.stdout.buffer.flush()
"""


def build(root, remote, controls):
    # No production test switch. The overlay has one fictitious URL and
    # a compiled-in temporary bare, and cannot start an SSH connection.
    src = Path("internal/encrypted/githubgit/ssh.go").resolve(strict=True)
    prefix, cut, _ = src.read_text().partition("func sshService(")
    assert cut
    for name in ("path/filepath", "syscall"):
        prefix = prefix.replace('\t"' + name + '"\n', "")
    stub = prefix + '''
func sshService(path, control string) (service, error) {
    if path != "synthetic-owner/disposable.git" { return nil, outergit.ErrInvalid }
    return func(ctx context.Context, verb string) (*exec.Cmd,error) {
        if verb != "upload-pack" && verb != "receive-pack" { return nil, outergit.ErrInvalid }
        git := gitCommand(ctx, BARE, verb, ".")
        if verb != "receive-pack" || os.Getenv("XDG_CONFIG_HOME") != WRITER { return git, nil }
        if _, err := os.Stat(CONTROL + "/mode"); os.IsNotExist(err) { return git, nil }
        args := append([]string{"-I","-B","-c",RELAY,CONTROL}, git.Args...)
        proxy := exec.CommandContext(ctx, PYTHON, args...)
        proxy.Dir, proxy.Env = git.Dir, git.Env
        return proxy, nil
    }, nil
}
'''
    for name, value in (("WRITER", root / "home0/config"), ("BARE", remote),
                        ("CONTROL", controls), ("PYTHON", sys.executable), ("RELAY", RELAY)):
        stub = stub.replace(name, json.dumps(str(value)))
    assert '"/usr/bin/ssh"' not in stub
    adapter = root / "adapter.go"
    adapter.write_text(stub)
    overlay = root / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(src): str(adapter)}}))
    binary = root / "disposable"
    subprocess.run(["go", "build", "-overlay=" + str(overlay), "-buildvcs=false",
                    "-trimpath", "-o", binary, "./cmd/engram"], check=True,
                   env=dict(os.environ, GOPROXY="off", GOTOOLCHAIN="local"))
    return binary


def expect_conflict(fn):
    try:
        fn()
    except RuntimeError as err:
        assert str(err) in ("sync/conflict", "recover/conflict"), err
    else:
        raise AssertionError("unverified write acknowledged")


def exercise(tr, remote, controls, note, exhaust):
    def git(directory, *args):
        return subprocess.check_output(["git", "--no-lazy-fetch", "-c", "core.hooksPath=/dev/null", *args],
                                       cwd=directory, env=tr.env, stderr=subprocess.DEVNULL).strip()

    def count():
        return int(git(remote, "rev-list", "--count", "refs/heads/main"))

    markers = []

    def accept(i, name):
        tr.accept(dict(agent=i, marker=name, calls=[]))
        markers.append(name)

    def publish(i):
        result = tr.enc(i, "sync", "--drain")
        assert result["state"] == "drained" and result["batches"] == 1
        assert result["queue"] == {"state": "empty", "commits": 0}

    def race(mode, wins, change, expect=publish):
        before = count()
        start = len(list(controls.glob("[0-9]*")))
        (controls / "mode").write_text(mode)
        with ThreadPoolExecutor(max_workers=1) as pool:
            job = pool.submit(expect, 0)
            try:
                for i in range(wins):
                    slot = controls / str(start + i)
                    deadline = time.monotonic() + 55
                    while not (slot / "arrived").exists():
                        if job.done():
                            job.result()
                            raise AssertionError("unexpected early completion")
                        assert time.monotonic() < deadline, "missing handoff"
                        time.sleep(0.02)
                    try:
                        change(i)
                        if i + 1 == wins:
                            (controls / "mode").write_text("pass")
                    finally:
                        (slot / "continue").touch()
                job.result()
            finally:
                (controls / "mode").unlink()
        slots = [controls / str(i) for i in range(start, len(list(controls.glob("[0-9]*"))))]
        return count() - before, [("included" if (s / "included").exists() else
                                  "rejected" if (s / "rejected").exists() else "other") for s in slots]

    def compete(i):
        accept(1, "peer-" + str(i))
        publish(1)

    def refuse(i):
        expect_conflict(lambda: publish(i))

    a, b, audit = tr.stores
    accept(0, "waiting")
    wins = 16 if exhaust else 6
    if exhaust:
        assert race("compete", wins, compete, refuse) == (wins, ["rejected"] * wins)
        assert tr.enc(0, "status", "--queue")["queue"] == {"state": "ready", "commits": 1}
        assert (a / "peer-15.md").read_text() == note("peer-15")
        print("Last pass read the competing child without another send", flush=True)
        publish(0)
    else:
        assert race("compete", wins, compete) == (wins + 1, ["rejected"] * wins + ["included"])
        print("Six authenticated losses then one publication in one drain", flush=True)

    def advance(_):
        tr.enc(1, "pull")
        assert (b / "lost-ack.md").read_text() == note("lost-ack")
        accept(1, "successor")
        publish(1)

    accept(0, "lost-ack")
    assert race("drop", 1, advance) == (2, ["included"])
    assert git(a, "rev-parse", "HEAD") == git(b, "rev-parse", "HEAD")
    assert tr.enc(0, "sync", "--drain")["state"] == "idle"
    print("Lost success under a successor, integrated without a duplicate", flush=True)

    accept(0, "unknown")
    lock = remote / "refs/heads/main.lock"
    lock.touch(exist_ok=False)
    try:
        assert race("pass", 0, None, refuse) == (0, ["rejected"])
    finally:
        lock.unlink()
    assert tr.enc(0, "status", "--queue")["queue"]["reason"] == "pending"
    refuse(0)
    expect_conflict(lambda: tr.enc(0, "recover"))
    assert tr.enc(0, "status")["state"] == "pending"
    compete(wins)
    assert tr.enc(0, "recover")["state"] == "superseded"
    tr.integrate_winner(0, [])
    publish(0)
    print("Unchanged parent stayed pending across restarts until verified exclusion", flush=True)

    def rekey(_):
        tr.enc(1, "pull")
        key = b / ".engram/pubkeys/alias.pub"
        for add in (True, False):
            if add:
                key.write_bytes((tr.root / "1.pub").read_bytes())
            else:
                key.unlink()
            tr.cli(1, "add", "-s", b, "add", "--all")
            tr.cli(1, "commit", "-s", b, "commit", "--no-sync", "-m", "change declarations",
                   "--key-home", tr.homes[1], private=True)
        assert tr.enc(1, "push")["state"] == "published"

    accept(0, "review")
    before = git(a, "rev-parse", "HEAD")
    assert race("compete", 1, rekey, refuse) == (1, ["rejected"])
    assert git(a, "rev-parse", "HEAD") == before
    assert tr.enc(0, "status", "--queue")["queue"]["reason"] == "checkpoint"
    tr.enc(0, "pull")
    publish(0)
    print("Transient key edits stopped the worker before a new handoff", flush=True)

    tr.enc(2, "clone", *tr.access, "--to", audit)
    tr.cli(2, "check", "-s", audit, "check", "--history")
    git(audit, "fsck", "--strict")
    for marker in markers:
        name = marker + ".md"
        assert (audit / name).read_text() == note(marker)
        assert len(git(audit, "log", "--format=%H", "--", name).splitlines()) == 1
    print("PASS", len(markers), "distinct notes in", count(), "publications", flush=True)


def main():
    if sys.argv[1:] not in ([], ["--exhaust"]) or not __debug__:
        raise SystemExit("use python3 -I -B tools/scoped/handoff_rehearsal.py [--exhaust]")
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    lib = runpy.run_path(str(Path(__file__).with_name("load.py")))
    with tempfile.TemporaryDirectory(prefix="engram-handoff-", dir=Path("/tmp").resolve()) as tmp:
        root = Path(tmp)
        remote, controls = root / "bare", root / "control"
        remote.mkdir()
        controls.mkdir()
        args = SimpleNamespace(agents=2, github=None, binary=build(root, remote, controls), shared=False)
        tr = lib["Trial"](root, args)
        subprocess.run(["git", "-c", "core.hooksPath=/dev/null", "init", "--bare", "--quiet",
                        "--template=", "--object-format=sha1", "--initial-branch=main", "."],
                       check=True, env=tr.env, cwd=remote)
        args.github = "synthetic-owner/disposable"
        lib["Trial"].setup.__globals__["create_private"] = lambda slug: "git@github.com:" + slug + ".git"
        tr.setup()
        exercise(tr, remote, controls, lib["note"], bool(sys.argv[1:]))


if __name__ == "__main__":
    main()
