#!/usr/bin/env python3
"""Lose an entire writer, then recover a sealed, unpublished range offline."""
import hashlib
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
    # The --checkpoint variant exercised encrypted backup/restore --checkpoint,
    # which 1.0.0-rc.14 removed: an identity is now a private key file and
    # its backup is a copy of that file.
    if not __debug__ or len(sys.argv) != 2:
        raise SystemExit("use python3 -I -B tools/scoped/pending_rehearsal.py /absolute/path/to/engram")
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    lib = runpy.run_path(str(Path(__file__).with_name("load.py")))
    opts = SimpleNamespace(agents=2, github=None, binary=Path(sys.argv[1]).resolve(strict=True), shared=False)
    with tempfile.TemporaryDirectory(prefix="engram-pending-", dir=Path("/tmp").resolve()) as tmp:
        tr = lib["Trial"](Path(tmp), opts)
        tr.setup()
        exercise(tr)
    print("PASS offline recovery of pending commits", flush=True)


def exercise(tr):
    peer, writer, auditor = tr.stores
    # The writer's private encrypted state: the per-clone state directory.
    home = tr.state(1, writer)
    outer, away = tr.root / "outer", tr.root / "away"
    vault = tr.root / "vault"
    vault.mkdir()
    identity, queue = vault / "identity.key", vault / "queue.enc"
    review = tr.root / "review"

    def git(directory, *args):
        return subprocess.check_output(["git", "--no-lazy-fetch", "-c", "core.hooksPath=/dev/null", *args],
                                       cwd=directory, env=tr.env, stderr=subprocess.DEVNULL)

    def head(directory):
        return git(directory, "rev-parse", "HEAD").strip()

    def refused(i, op, *args, kind="conflict"):
        try:
            tr.enc(i, op, *args)
        except RuntimeError as err:
            assert str(err) == op + "/" + kind, err
        else:
            raise AssertionError("unexpected approval for " + op)

    def clone(i):
        tr.enc(i, "clone", tr.stores[i], *tr.access, "--name", "Replacement",
               "--email", "replacement@example.invalid")

    def record(i, label):
        tr.accept(dict(agent=i, marker=label, calls=[]))

    def declarations(i, label):
        store = tr.stores[i]
        tr.cli(i, "add", "-s", store, "add", "--all")
        tr.cli(i, "commit", "-s", store, "commit", "--no-sync", "-m", label,
               "--private-key", tr.keys[i])

    def state():
        return (home / "scoped-v1.state").read_bytes(), head(writer), git(writer, "ls-files", "-s")

    outer.rename(away)
    # Back up the identity: copy the private key file, then check the copy
    # opens to the same public key.
    shutil.copyfile(tr.keys[1], identity)
    copy = tr.root / "identity-copy.pub"
    tr.cli(1, "key.public", "key", "public", "--private-key", identity, "--out", copy)
    assert copy.read_bytes() == (tr.root / "1.pub").read_bytes()
    backup = ["--pending", "--out", queue]
    refused(1, "backup", *backup)
    binary = b"\x00synthetic-attachment\xff\n" + os.urandom(4096)
    attachment = writer / "first.bin"
    attachment.write_bytes(binary)
    record(1, "pending-first")
    attachment.unlink()
    record(1, "pending-second")
    expected = state()
    lineage = git(writer, "rev-list", "--objects", "HEAD")
    (writer / "draft.bin").write_bytes(b"draft")
    refused(1, "backup", *backup)
    (writer / "draft.bin").unlink()
    refused(1, "backup", "--pending", "--out", home / "bad.enc")
    assert not queue.exists() and not (home / "bad.enc").exists()
    saved = tr.enc(1, "backup", *backup)
    raw = queue.read_bytes()
    digest = hashlib.sha256(raw).hexdigest()
    assert saved["state"] == "backed-up-pending" and saved["backup_sha256"] == digest
    assert saved["pending_commits"] == 2 and queue.stat().st_mode & 0o777 == 0o600
    for secret in (b"pending-first", b"pending-second", binary, expected[1], b"first.bin", *tr.secrets(1)):
        assert secret not in raw
    refused(1, "backup", *backup)
    assert queue.read_bytes() == raw and expected == state()
    print("Sealed two offline commits including a deleted binary", flush=True)

    # Destroy only this disposable writer: its checkout, its encrypted
    # state and its private key file. The other writer advances the
    # published history without seeing any of the first writer's work.
    shutil.rmtree(home)
    shutil.rmtree(writer)
    tr.keys[1].unlink()
    away.rename(outer)
    record(0, "peer-advance")
    assert tr.enc(0, "sync", "--drain")["state"] == "drained"
    shutil.copyfile(identity, tr.keys[1])
    clone(1)
    assert head(writer) == head(peer)
    remote = git(outer / "outer.git", "rev-parse", "refs/heads/main")
    current = state()
    outer.rename(away)

    def restore(path=queue, pin=digest, to=review):
        return ["--pending", "--in", path, "--expect-backup", pin, "--to", to]

    refused(0, "restore", *restore(), kind="trust")
    refused(1, "restore", *restore(pin="0" * 64), kind="trust")
    for pos, value in enumerate((b"", raw[:4], b"\xff" * 4 + raw[4:], raw[:-1],
                                 raw[:6] + bytes([raw[6] ^ 1]) + raw[7:],
                                 raw[:-1] + bytes([raw[-1] ^ 1]), raw + b"\x00")):
        bad = vault / ("bad-" + str(pos))
        bad.write_bytes(value)
        refused(1, "restore", *restore(bad, hashlib.sha256(value).hexdigest()), kind="trust")
    refused(1, "restore", *restore(to=home / "review"))
    assert not review.exists() and not (home / "review").exists() and current == state()
    result = tr.enc(1, "restore", *restore())
    assert result["state"] == "restored-for-review" and result["pending_commits"] == 2
    assert result["backup_sha256"] == digest and result["pin"] == remote.decode().strip()
    refused(1, "restore", *restore())
    assert expected[1] == head(review) and expected[2] == git(review, "ls-files", "-s")
    assert git(review, "rev-list", "--objects", "HEAD") == lineage
    assert git(review, "show", "HEAD^:first.bin") == binary
    assert not (review / "first.bin").exists() and not (review / "peer-advance.md").exists()
    assert not git(review, "remote") and not git(review, "status", "--porcelain")
    assert (review / ".git/engram-encrypted-v1").is_file()
    git(review, "fsck", "--strict")
    tr.cli(1, "check", "-s", review, "check", "--history")
    assert current == state() and not (writer / "pending-first.md").exists()
    away.rename(outer)
    assert remote == git(outer / "outer.git", "rev-parse", "refs/heads/main")
    print("Verified the exact review history without changing the new checkout", flush=True)

    # Simulate explicit review of only these two disjoint synthetic notes.
    for name in ("pending-first.md", "pending-second.md"):
        assert not (writer / name).exists()
        (writer / name).write_bytes((review / name).read_bytes())
    tr.cli(1, "add", "-s", writer, "add", "--all")
    tr.cli(1, "commit", "-s", writer, "commit", "--no-sync", "-m", "Approved two recovered notes")
    refused(1, "restore", *restore(to=tr.root / "busy"))
    assert tr.enc(1, "sync", "--drain")["state"] == "drained"
    assert tr.enc(1, "sync", "--drain")["state"] == "idle"
    clone(2)
    assert head(auditor) == head(writer)
    for name in ("pending-first.md", "pending-second.md", "peer-advance.md"):
        assert (auditor / name).read_bytes() == (writer / name).read_bytes()
        assert len(git(auditor, "rev-list", "HEAD", "--", name).splitlines()) == 1

    alias = writer / ".engram/pubkeys/alias.pub"
    alias.write_bytes((tr.root / "1.pub").read_bytes())
    declarations(1, "add declaration")
    alias.unlink()
    declarations(1, "restore declaration")
    refused(1, "backup", "--pending", "--out", vault / "changed.enc")
    assert not (vault / "changed.enc").exists()
    print("Confirmed one copy of each approved note and rejected reverted key edits", flush=True)


if __name__ == "__main__":
    main()
