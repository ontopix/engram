#!/usr/bin/env python3
"""Exercise rollback and independent pin comparison in a disposable local channel."""
import os
from pathlib import Path
import resource
import runpy
import shutil
import subprocess
import sys
import tempfile
from types import SimpleNamespace


def main():
    if not __debug__ or len(sys.argv) != 2 or not Path(sys.argv[1]).is_absolute():
        raise SystemExit("use python3 -I -B tools/scoped/fork_rehearsal.py /absolute/path/to/engram")
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    path = Path(__file__).resolve().parent
    cp = runpy.run_path(str(path / "checkpoint.py"))
    lib = runpy.run_path(str(path / "load.py"))
    args = SimpleNamespace(agents=2, github=None, binary=Path(sys.argv[1]).resolve(strict=True), shared=False)
    with tempfile.TemporaryDirectory(prefix="engram-fork-", dir=Path("/tmp").resolve()) as tmp:
        tr = lib["Trial"](Path(tmp), args)
        tr.env["GIT_ALLOW_PROTOCOL"] = ""
        tr.setup()
        exercise(tr, cp)
    print("PASS disposable divergent histories and recovery", flush=True)


def exercise(tr, cp):
    ref = "refs/heads/main"
    location = tr.root / "outer"
    bare = location / "outer.git"
    assert tr.args.github is None and bare.resolve(strict=True) == bare
    assert tr.remote == location and tr.access[:2] == ["--ref", ref]
    first = tr.enc(0, "status")["pin"]
    assert tr.enc(1, "status")["pin"] == first

    def git(repo, *args, data=b""):
        return subprocess.check_output(["/usr/bin/git", "--no-lazy-fetch", "--no-replace-objects",
                                        "-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never",
                                        *args], input=data, cwd=repo, env=tr.env,
                                       stderr=subprocess.DEVNULL, timeout=30)

    def capture(name, pin):
        # Copy only what a client of this view can acquire. A service may
        # still have unreachable objects from other views in its own store.
        copy = tr.root / name
        copy.mkdir()
        git(copy, "init", "--template=", "--bare", "-q")
        assert git(bare, "rev-parse", ref).decode().strip() == pin
        pack = git(bare, "pack-objects", "--stdout", "--revs", data=pin.encode() + b"\n")
        git(copy, "index-pack", "--stdin", data=pack)
        git(copy, "update-ref", ref, pin, "0" * len(pin))
        receipt = cp["audit"](copy, str(location), ref, [first, pin])
        assert receipt["head"] == pin and receipt["observations"] == [1, 2]
        return copy, pin + ":" + receipt["digest"]

    def denied(op, *args, kind="trust"):
        try:
            tr.enc(0, op, *args)
        except RuntimeError as err:
            assert str(err) == op + "/" + kind, err
        else:
            raise AssertionError("inconsistent observation accepted")

    def snapshot():
        return ((tr.state(0, tr.stores[0]) / "scoped-v1.state").read_bytes(),
                git(tr.stores[0], "rev-parse", "HEAD"), git(tr.stores[0], "ls-files", "-s"),
                git(tr.stores[0], "status", "--porcelain"), git(bare, "rev-parse", ref))

    # The identity backup is a copy of the private key file.
    identity = tr.root / "identity.key"
    shutil.copyfile(tr.keys[0], identity)
    tr.accept(dict(agent=0, marker="left", calls=[]))
    left = tr.enc(0, "sync", "--drain")["pin"]
    copy_a, a = capture("left.git", left)
    # Model a server showing the same signed ancestor again. Only the
    # temporary, locally created service is changed. No client state is reset.
    git(bare, "update-ref", "--no-deref", ref, first, left)
    old = snapshot()
    denied("pull")
    assert snapshot() == old
    print("Existing writer rejected remote rollback with its local state intact", flush=True)

    tr.accept(dict(agent=1, marker="right", calls=[]))
    right = tr.enc(1, "sync", "--drain")["pin"]
    assert right != left
    copy_b, b = capture("right.git", right)
    for copy in (copy_a, copy_b):
        try:
            cp["audit"](copy, str(location), ref, [a, b])
        except cp["Rejected"] as err:
            assert str(err) == "unconfirmed-pin", err
        else:
            raise AssertionError("incompatible histories were combined")
    print("Two valid signed children, both joint comparisons refused", flush=True)

    tr.accept(dict(agent=0, marker="waiting", calls=[]))
    old = snapshot()
    denied("pull")
    denied("sync", "--drain")
    assert snapshot() == old and tr.enc(0, "status")["pin"] == left
    assert tr.enc(0, "status", "--queue")["queue"] == {"state": "ready", "commits": 1}
    print("Incompatible history blocked integration and publication, waiting change intact", flush=True)

    # 1.0.0-rc.14 removed checkpoint backups (backup/restore --checkpoint).
    # The steps that restored A's protected observation into an empty home
    # and required it to refuse clone and export at the stale common pin
    # are therefore gone. The control below remains: a copied key file in a
    # different, empty user environment carries no minimum observation.
    tr.homes[0] = tr.root / "unbound"
    tr.homes[0].mkdir()
    tr.keys[0] = tr.root / "keys" / "restored.key"
    shutil.copyfile(identity, tr.keys[0])
    target = tr.root / "replacement"
    request = [target, "--ref", ref, "--root-key", tr.root / "0.pub"]
    # A cold observation classifies a missing required ancestor as a conflict.
    denied("clone", *request, "--pin", left, kind="conflict")
    assert not os.path.lexists(target) and not os.path.lexists(tr.state(0, target))
    # Negative control for the guarantee: a common genesis pin alone
    # cannot identify the missing child. This is a separate lab decision.
    assert tr.enc(0, "clone", *request, "--pin", first)["pin"] == right
    assert (target / "right.md").is_file() and not (target / "left.md").exists()
    assert git(bare, "rev-parse", ref) == old[-1] and not git(target, "remote")
    print("Retained latest pin refused the fork. Genesis alone allowed the other valid branch.", flush=True)


if __name__ == "__main__":
    main()
