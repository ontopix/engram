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
    if not __debug__ or len(sys.argv) < 2 or sys.argv[2:] not in ([], ["--checkpoint"]):
        raise SystemExit("use python3 -I -B tools/scoped/pending_rehearsal.py /absolute/path/to/engram [--checkpoint]")
    os.umask(0o077)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    lib = runpy.run_path(str(Path(__file__).with_name("load.py")))
    opts = SimpleNamespace(agents=2, github=None, binary=Path(sys.argv[1]).resolve(strict=True), shared=False)
    with tempfile.TemporaryDirectory(prefix="engram-pending-", dir=Path("/tmp").resolve()) as tmp:
        tr = lib["Trial"](Path(tmp), opts)
        tr.setup()
        exercise(tr, bool(sys.argv[2:]))
    print("PASS offline recovery of pending commits", flush=True)


def exercise(tr, checkpoint=False):
    peer, writer, auditor = tr.stores
    home = tr.homes[1]
    outer, away = tr.root / "outer", tr.root / "away"
    vault = tr.root / "vault"
    vault.mkdir()
    identity, queue = vault / "identity.enc", vault / "queue.enc"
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
        tr.enc(i, "clone", *tr.access, "--to", tr.stores[i], "--name", "Replacement",
               "--email", "replacement@example.invalid")

    def record(i, label):
        tr.accept(dict(agent=i, marker=label, calls=[]))

    def declarations(i, label):
        store = tr.stores[i]
        tr.cli(i, "add", "-s", store, "add", "--all")
        tr.cli(i, "commit", "-s", store, "commit", "--no-sync", "-m", label,
               "--key-home", tr.homes[i], private=True)

    def state():
        return (home / "scoped-v1.state").read_bytes(), head(writer), git(writer, "ls-files", "-s")

    outer.rename(away)
    if checkpoint:
        old_state = (home / "scoped-v1.state").read_bytes()
        saved_pin = tr.enc(1, "status")["pin"]
        info = tr.enc(1, "backup", "--checkpoint", "--out", identity)
        image = identity.read_bytes()
        checksum = hashlib.sha256(image).hexdigest()
        assert info["state"] == "backed-up-checkpoint" and info["pin"] == saved_pin
        assert info["backup_sha256"] == checksum and "pending_commits" not in info
        assert identity.stat().st_mode & 0o777 == 0o600
        for secret in (saved_pin.encode(), tr.keys[1], os.fsencode(outer), b"refs/heads/main", os.fsencode(writer)):
            assert secret not in image
        refused(1, "backup", "--checkpoint", "--out", identity)
        refused(1, "backup", "--checkpoint", "--out", home / "inside.enc")
        assert identity.read_bytes() == image
    else:
        assert tr.enc(1, "backup", "--out", identity)["state"] == "backed-up"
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
    for secret in (b"pending-first", b"pending-second", binary, expected[1], b"first.bin", tr.keys[1]):
        assert secret not in raw
    refused(1, "backup", *backup)
    assert queue.read_bytes() == raw and expected == state()
    print("Sealed two offline commits including a deleted binary", flush=True)

    # Destroy only this disposable writer. The other writer advances the
    # published history without seeing any of the first writer's work.
    shutil.rmtree(home)
    shutil.rmtree(writer)
    away.rename(outer)
    record(0, "peer-advance")
    assert tr.enc(0, "sync", "--drain")["state"] == "drained"
    home.mkdir()
    if checkpoint:
        outer.rename(away)
        options = ["--checkpoint", "--in", identity, "--expect-backup", checksum]
        refused(1, "restore", "--in", identity, kind="trust")
        refused(1, "restore", *options[:-1], "0" * 64, kind="trust")
        altered = vault / "altered.enc"
        damaged = image[:-1] + bytes([image[-1] ^ 1])
        altered.write_bytes(damaged)
        refused(1, "restore", "--checkpoint", "--in", altered, "--expect-backup",
                hashlib.sha256(damaged).hexdigest(), kind="trust")
        original = tr.keys[1]
        try:
            tr.keys[1] = tr.keys[0]
            refused(1, "restore", *options, kind="trust")
        finally:
            tr.keys[1] = original
        assert not list(home.iterdir())
        restored = tr.enc(1, "restore", *options)
        assert restored["state"] == "restored-checkpoint" and restored["pin"] == saved_pin
        assert restored["fingerprint"] == info["fingerprint"] and restored["backup_sha256"] == checksum
        refused(1, "restore", *options)
        refused(1, "backup", "--out", vault / "weaker.enc")
        assert not (vault / "weaker.enc").exists()
        # The mutable journal is bound to this installation. Neither its
        # disappearance nor a valid older image may reopen an unbound identity.
        state_file = home / "scoped-v1.state"
        bound = state_file.read_bytes()
        state_file.unlink()
        refused(1, "status", kind="trust")
        state_file.write_bytes(old_state)
        refused(1, "status", kind="trust")
        state_file.write_bytes(bound)
        assert tr.enc(1, "status")["pin"] == saved_pin
        assert not writer.exists()
        outer_path = tr.access.copy()
        outer_path[1] = tr.root / "other-location"
        refused(1, "clone", *outer_path, "--to", writer, kind="trust")
        assert not writer.exists()
        away.rename(outer)
        print("Offline checkpoint restoration, destination and journal binding verified", flush=True)
    else:
        assert tr.enc(1, "restore", "--in", identity)["state"] == "restored"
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

    if checkpoint:
        latest = tr.enc(1, "status")["pin"]
        assert latest != saved_pin
        updated = vault / "renewed.enc"
        newer = tr.enc(1, "backup", "--checkpoint", "--out", updated)
        assert newer["pin"] == latest
        second = tr.root / "second"
        second.mkdir()
        try:
            tr.homes[1] = second
            refused(1, "restore", "--checkpoint", "--in", identity, "--expect-backup",
                    newer["backup_sha256"], kind="trust")
            assert tr.enc(1, "restore", "--checkpoint", "--in", updated, "--expect-backup",
                          newer["backup_sha256"])["pin"] == latest
            # Deliberately omit the root file. The protected original
            # signer is A, distinct from the replacement environment B.
            copy = tr.root / "renewed-checkout"
            assert tr.enc(1, "clone", *tr.access[:4], "--pin", latest, "--to", copy)["pin"] == latest
            assert head(copy) == head(writer)
            (second / "scoped-v1.state").write_bytes(bound)
            refused(1, "status", kind="trust")
        finally:
            tr.homes[1] = home
        print("Renewed checkpoint recovered the latest publication and original signer", flush=True)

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
