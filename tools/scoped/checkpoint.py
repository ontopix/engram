#!/usr/bin/env python3
"""Compare independently retained pins against an offline scoped Git capture.

Only for a private, operator-created bare replica. No decryption or Engram
state. A pin must come from an earlier authenticated observation.
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys


crypto = runpy.run_path(str(Path(__file__).resolve().parents[1] / "encrypted-transport/primitives.py"))
Rejected = crypto["Rejected"]
require = crypto["require"]
digest = crypto["digest"]
MiB = 1 << 20
PART = 32 * MiB
WHO = b"Engram <transport@example.invalid> 946684800 +0000\n"
TAIL = b"author " + WHO + b"committer " + WHO + b"\nEngram encrypted transport\n"
PREFIX = b"engram-scoped/v1\n"
FIELDS = ["Channel", "Destination", "Ref", "Number", "Parent", "Previous", "Author", "Roots", "Payload"]


def hexid(value, width):
    return type(value) is str and len(value) == width and re.fullmatch("[0-9a-f]+", value)


def signer(pair):
    require(type(pair) is dict and list(pair) == ["Pair", "Key"] and hexid(pair["Pair"], 64), "pair")
    k = pair["Key"]
    require(type(k) is list and len(k) == 32 and all(type(b) is int and 0 <= b < 256 for b in k), "key")
    return crypto["point"](bytes(k))


def check_record(raw, signature, destination, ref, parent, packet):
    require(raw.startswith(PREFIX) and len(signature) == 64, "profile")
    r = json.loads(raw[len(PREFIX):].decode("ascii"))
    require(type(r) is dict and list(r) == FIELDS, "fields")
    require(type(r["Number"]) is int and 0 < r["Number"] < 2**63 and hexid(r["Channel"], 32), "sequence")
    require(r["Destination"] == destination and r["Ref"] == ref, "binding")
    require(r["Parent"] == parent and (hexid(r["Previous"], 64) if parent else r["Previous"] == ""), "link")
    require(r["Payload"] == digest(packet), "payload")
    roots = r["Roots"]
    require(type(roots) is list and 1 <= len(roots) <= 256, "roots")
    require(len({signer(pair) for pair in roots}) == len(roots), "duplicate-key")
    ids = [pair["Pair"] for pair in roots]
    require(ids == sorted(set(ids)), "root-order")
    key = signer(r["Author"])
    # All strings have been narrowed to lowercase hex or the approved ASCII ref.
    require(raw == PREFIX + json.dumps(r, separators=(",", ":")).encode("ascii"), "canonical")
    msg = hashlib.sha256(b"engram-scoped/v1/signature\0" + raw).digest()
    require(crypto["verifies"](key, msg, signature), "signature")
    check_packet(packet, len(roots))
    return r, digest(raw + signature)


def check_age(data):
    pos = 0

    def take(n):
        nonlocal pos
        require(n <= len(data) - pos, "age-length")
        pos += n
        return bytes(data[pos-n:pos])

    def field(n):
        line = take((n * 8 + 5) // 6)
        decoded = base64.b64decode(line + b"=" * (-len(line) % 4), validate=True)
        require(len(decoded) == n and base64.b64encode(decoded).rstrip(b"=") == line and take(1) == b"\n",
                "age-base64")
        return line

    intro, stanza = b"age-encryption.org/v1\n", b"-> mlkem768x25519 "
    require(take(len(intro)) == intro, "age-format")
    seen = set()
    while data[pos:pos+len(stanza)] == stanza:
        pos += len(stanza)
        arg = field(1120)
        require(len(seen) < 256 and arg not in seen, "stanzas")
        seen.add(arg)
        field(32)
    require(seen and take(4) == b"--- ", "age-footer")
    field(32)
    encrypted = len(data) - pos - 16
    require(encrypted == 16 or (encrypted > 16 and not 0 < encrypted % (65536 + 16) <= 16), "age-payload")
    return len(seen)


def check_packet(raw, roots):
    data = memoryview(raw)
    pos = 0

    def number():
        nonlocal pos
        require(len(data) - pos >= 4, "packet-length")
        pos += 4
        return int.from_bytes(data[pos-4:pos], "big")

    def block(low, high):
        nonlocal pos
        n = number()
        require(low <= n <= min(len(data) - pos, high), "box-length")
        pos += n
        return data[pos-n:pos]

    count = number()
    require(1 <= count <= 256, "box-count")
    for i in range(count):
        recipients = check_age(block(1, 2 * MiB))
        require(i or recipients == roots, "recipient-count")
        require(check_age(block(1, 64 * MiB)) == 1, "data-count")
    last = -1
    while pos < len(data):
        index = number()
        require(last < index < count, "archive-index")
        block(28, 2 * MiB + 128)
        last = index


def frame(read, oid):
    width = len(oid)
    commit = read(oid, "commit", 512)
    name = rb"([0-9a-f]{%d})" % width
    match = re.fullmatch(b"tree " + name + b"\n(?:parent " + name + b"\n)?" + re.escape(TAIL), commit)
    require(match, "commit")
    tree, parent = (v.decode() for v in match.groups(b""))

    def entries(raw, headers):
        for header in headers:
            n = len(header) + width // 2
            require(raw.startswith(header) and len(raw) >= n, "entry")
            yield raw[len(header):n].hex()
            raw = raw[n:]
        require(not raw, "tree")

    parts, record, sig = entries(read(tree, "tree", 512), [b"40000 parts\0", b"100644 record\0", b"100644 signature\0"])
    chunks = read(parts, "tree", 512)
    count, rest = divmod(len(chunks), len(b"100644 00000000\0") + width // 2)
    require(not rest and 1 <= count <= 3, "parts")
    packet = bytearray()
    for i, part in enumerate(entries(chunks, [b"100644 %08d\0" % j for j in range(count)])):
        piece = read(part, "blob", PART)
        require(piece and (i == count-1 or len(piece) == PART), "part-length")
        packet.extend(piece)
    return parent, read(record, "blob", MiB), read(sig, "blob", 64), packet


def destination_id(remote):
    """Preserve the original signed GitHub name across SSH and HTTPS."""
    if not remote.startswith("/"):
        match = re.fullmatch(
            r"(?:git@github\.com:|https://github\.com/)"
            r"([a-zA-Z0-9](?:[a-zA-Z0-9-]{0,37}[a-zA-Z0-9])?)/([a-zA-Z0-9._-]{1,100})\.git",
            remote,
        )
        require(match and "--" not in match[1] and not match[2].lower().endswith((".", ".git")), "binding")
        remote = f"git@github.com:{match[1]}/{match[2]}.git"
    return digest(remote.encode())


def walk(read, tip, remote, ref, pins):
    """Check all links backwards. No result or checkpoint until genesis."""
    require(len(tip) in (40, 64) and hexid(tip, len(tip)), "tip")
    require(re.fullmatch(r"refs/heads/[A-Za-z0-9._/-]+", ref) and remote, "binding")
    expected = []
    for pin in pins:
        oid, sep, signed = pin.partition(":")
        require(hexid(oid, len(tip)) and (not sep or hexid(signed, 64)), "pin")
        expected.append((oid, signed))
    require(expected, "pin")
    destination = destination_id(remote)
    child, oid, result = None, tip, None
    checked = {}
    while oid:
        parent, raw, signature, packet = frame(read, oid)
        r, signed = check_record(raw, signature, destination, ref, parent, packet)
        del packet
        if child is None:
            result = dict(head=tip, digest=signed, publications=r["Number"])
        else:
            require(child["Number"] == r["Number"] + 1 and child["Channel"] == r["Channel"] and
                    child["Previous"] == signed and child["Author"] in r["Roots"], "continuity")
        require(oid not in checked, "repeated")
        checked[oid] = (signed, r["Number"])
        child, oid = r, parent
    require(child["Number"] == 1 and child["Author"] in child["Roots"], "genesis")
    require(all(p in checked and (not d or d == checked[p][0]) for p, d in expected), "unconfirmed-pin")
    result["observations"] = [checked[p][1] for p, _ in expected]
    return result


def audit(bare, remote, ref, pins):
    """The operator owns the bare replica and excludes concurrent writers."""
    require(bare.is_absolute() and bare == bare.resolve(strict=True) and bare.is_dir(), "capture")
    require(bare.stat().st_uid == os.geteuid() and bare.stat().st_mode & 0o077 == 0, "private")
    require(all(not os.path.lexists(bare / p) for p in
                ("shallow", "commondir", "info/grafts", "objects/info/alternates",
                 "objects/info/http-alternates", "refs/replace")), "overlays")
    cmd = ["/usr/bin/git", "--no-optional-locks", "--no-replace-objects", "--no-lazy-fetch",
           "--git-dir=" + str(bare), "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
           "-c", "protocol.allow=never"]
    options = dict(cwd="/", stderr=subprocess.DEVNULL,
                   env=dict(PATH="/usr/bin:/bin", LC_ALL="C", GIT_CONFIG_GLOBAL=os.devnull,
                            GIT_CONFIG_NOSYSTEM="1", GIT_ALLOW_PROTOCOL="", GIT_TERMINAL_PROMPT="0"))

    def query(*args):
        return subprocess.check_output(cmd + list(args), stdin=subprocess.DEVNULL, timeout=30, **options)

    def head():
        rows = query("for-each-ref", "--count=2", "--format=%(objectname) %(refname) %(symref)").decode("ascii")
        oid = rows.partition(" ")[0]
        require(rows == oid + " " + ref + " \n", "branch")
        return oid

    require(query("rev-parse", "--is-bare-repository") == b"true\n", "bare")
    tip = head()
    fmt = query("rev-parse", "--show-object-format").strip()
    require((fmt, len(tip)) in ((b"sha1", 40), (b"sha256", 64)), "format")
    seen = set()
    with subprocess.Popen(cmd + ["cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          **options) as batch:
        def read(oid, kind, limit):
            require(hexid(oid, len(tip)), "object-id")
            batch.stdin.write(oid.encode() + b"\n")
            batch.stdin.flush()
            header = batch.stdout.readline(128).split()
            require(len(header) == 3 and header[:2] == [oid.encode(), kind.encode()], "object")
            n = int(header[2])
            require(0 < n <= limit, "object-size")
            raw = batch.stdout.read(n)
            require(len(raw) == n and batch.stdout.read(1) == b"\n", "truncated")
            h = hashlib.new(fmt.decode())
            h.update(f"{kind} {n}\0".encode())
            h.update(raw)
            require(h.hexdigest() == oid, "object-digest")
            seen.add(oid)
            return raw

        try:
            result = walk(read, tip, remote, ref, pins)
            batch.stdin.close()
            require(batch.wait(timeout=10) == 0 and not batch.stdout.read(1), "reader")
        finally:
            if batch.poll() is None:
                batch.kill()
    with subprocess.Popen(cmd + ["cat-file", "--batch-all-objects", "--batch-check=%(objectname)"],
                          stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, **options) as inventory:
        try:
            result["objects"] = len(seen)
            for row in inventory.stdout:
                oid = row.rstrip(b"\n").decode("ascii")
                require(oid in seen, "extra-object")
                seen.remove(oid)
            require(not seen and inventory.wait(timeout=10) == 0 and head() == tip, "capture-changed")
        finally:
            if inventory.poll() is None:
                inventory.kill()
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bare", type=Path, help="absolute path of a fresh private bare capture")
    parser.add_argument("--remote", required=True, help="exact encrypted destination string, never contacted")
    parser.add_argument("--ref", required=True)
    parser.add_argument("--pin", action="append", required=True, help="independent Git ID or ID:record-digest")
    args = parser.parse_args()
    try:
        result = audit(args.bare, args.remote, args.ref, args.pin)
    except (Rejected, OSError, ValueError, RecursionError, subprocess.SubprocessError) as err:
        category = str(err) if isinstance(err, Rejected) else "capture"
        sys.exit("Unable to verify encrypted history (" + category + ")")
    print(json.dumps(result, sort_keys=True))


if __name__ == "__main__":
    main()
