"""Independent offline witness tests. The bodies exercise framing, not decryption."""
import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import checkpoint as cp


REMOTE = "git@github.com:synthetic-owner/example.git"
REF = "refs/heads/main"


def u32(n):
    return n.to_bytes(4, "big")


def body():
    def line(n):
        return base64.b64encode(b"x" * n).rstrip(b"=") + b"\n"

    wire = (b"age-encryption.org/v1\n-> mlkem768x25519 " + line(1120) +
            line(32) + b"--- " + line(32) + bytes(33))
    return u32(1) + (u32(len(wire)) + wire) * 2


class Checkpoint(unittest.TestCase):
    def setUp(self):
        try:
            self.a = cp.crypto["Signer"]()
        except cp.crypto["Unavailable"]:
            self.skipTest("requires trusted libsodium 1.0.21 or later")
        self.addCleanup(self.a.close)
        self.b = cp.crypto["Signer"]()
        self.addCleanup(self.b.close)
        self.objects = {}
        self.format = "sha1"

    def add(self, kind, value):
        raw = f"{kind} {len(value)}\0".encode() + value
        oid = hashlib.new(self.format, raw).hexdigest()
        self.objects[oid] = (kind, value)
        return oid

    def read(self, oid, kind, limit):
        actual, raw = self.objects[oid]
        self.assertEqual(actual, kind)
        self.assertLessEqual(len(raw), limit)
        return raw

    def publish(self, parent=None, writer=None, grant=None, packet=None, mutate=None,
                wrong_signature=False, **override):
        def pair(s):
            return dict(Pair=cp.digest(s.public), Key=list(s.public))

        def item(name, oid):
            return name + b"\0" + bytes.fromhex(oid)

        writer = writer or self.a
        prev, signed, number = parent or ("", "", 0)
        data = packet if packet is not None else body()
        r = dict(Channel="a" * 32, Destination=cp.digest(REMOTE.encode()), Ref=REF, Number=number+1,
                 Parent=prev, Previous=signed, Author=pair(writer), Roots=[pair(grant or writer)],
                 Payload=cp.digest(data))
        r.update(override)
        raw = b"engram-scoped/v1\n" + json.dumps(r, separators=(",", ":")).encode()
        if mutate:
            raw = mutate(raw)
        sig = writer.sign(hashlib.sha256(b"engram-scoped/v1/signature\0" + raw).digest())
        if wrong_signature:
            sig = sig[:-1] + bytes([sig[-1] ^ 1])
        parts = self.add("tree", item(b"100644 00000000", self.add("blob", data)))
        tree = self.add("tree", item(b"40000 parts", parts) +
                        item(b"100644 record", self.add("blob", raw)) +
                        item(b"100644 signature", self.add("blob", sig)))
        commit = "tree " + tree + "\n"
        if parent:
            commit += "parent " + prev + "\n"
        oid = self.add("commit", commit.encode() + cp.TAIL)
        return oid, cp.digest(raw + sig), number+1

    def verify(self, tip, *points):
        return cp.walk(self.read, tip[0], REMOTE, REF, list(points))

    def test_https_and_ssh_share_one_repository_identity(self):
        base = self.publish()
        https = "https://github.com/synthetic-owner/example.git"
        self.assertEqual(cp.walk(self.read, base[0], https, REF, [base[0]]), self.verify(base, base[0]))
        for remote in (https.replace("example", "other"), https.replace("owner", "Owner"),
                       https.replace("github.com", "user@github.com"), https + "?x",
                       https.replace("github.com", "github.com:443"), "https://github.com/a--b/c.git"):
            with self.assertRaises(cp.Rejected):
                cp.walk(self.read, base[0], remote, REF, [base[0]])
        self.assertEqual(cp.destination_id("/path/private"), cp.digest(b"/path/private"))

    def test_conflicting_witnesses_and_rollback(self):
        base = self.publish()
        left = self.publish(base)
        right = self.publish(base, grant=self.b)
        final = self.publish(right, writer=self.b)
        self.assertEqual(self.verify(left, base[0])["publications"], 2)
        proof = self.verify(final, base[0], right[0] + ":" + right[1])
        self.assertEqual(proof["observations"], [1, 2])
        for tip, pins in [(left, [right[0]]), (final, [left[0], right[0]]), (base, [final[0]]),
                          (final, [base[0] + ":" + left[1]]), (base, []), (base, [base[0] + ":"])]:
            with self.assertRaises(cp.Rejected):
                self.verify(tip, *pins)

    def test_invalid_authority_and_links(self):
        base = self.publish()
        retired = self.publish(base, grant=self.b)
        for tip in [self.publish(grant=self.b), self.publish(base, writer=self.b),
                    self.publish(retired), self.publish(base, wrong_signature=True),
                    self.publish(base, Channel="b"*32), self.publish(base, Previous="0"*64),
                    self.publish(base, Number=3), self.publish(base, Number=True),
                    self.publish(base, Ref="refs/heads/another"), self.publish(base, Destination="1"*64),
                    self.publish(base, mutate=lambda r: r + b"\n"),
                    self.publish(base, mutate=lambda r: r.replace(b'"Number":2', b'"Number":1,"Number":2')),
                    self.publish(base, Payload="0"*64)]:
            with self.assertRaises(cp.Rejected):
                self.verify(tip, tip[0])

    def test_validly_signed_malformed_payloads(self):
        packet = body()
        for malformed in [packet[:-2], packet[:30], packet + b"\0",
                          packet.replace(b"mlkem768x25519", b"unknown", 1),
                          packet + u32(1) + u32(28) + bytes(28),
                          packet + (u32(0) + u32(28) + bytes(28))*2]:
            tip = self.publish(packet=malformed)
            with self.assertRaises(cp.Rejected):
                self.verify(tip, tip[0])

    def test_real_bare_exact_closure(self):
        for fmt in ("sha1", "sha256"):
            self.format = fmt
            self.objects.clear()
            first = self.publish()
            tip = self.publish(first)
            with tempfile.TemporaryDirectory() as work:
                root = Path(work).resolve()

                def git(*args, data=b""):
                    return subprocess.check_output(["/usr/bin/git", "--no-lazy-fetch", "-c",
                                                    "core.hooksPath=/dev/null", *args], input=data, cwd=root,
                                                   env=dict(PATH="/usr/bin:/bin", GIT_CONFIG_GLOBAL=os.devnull,
                                                            GIT_CONFIG_NOSYSTEM="1", GIT_ALLOW_PROTOCOL="")).strip()

                git("init", "--bare", "--template=", "-q", "--object-format=" + fmt)
                for oid, (kind, raw) in self.objects.items():
                    self.assertEqual(git("hash-object", "-t", kind, "-w", "--stdin", data=raw), oid.encode())
                git("update-ref", REF, tip[0])
                self.assertEqual(cp.audit(root, REMOTE, REF, [first[0]])["digest"], tip[1])
                git("update-ref", "refs/heads/extra", first[0])
                with self.assertRaisesRegex(cp.Rejected, "branch"):
                    cp.audit(root, REMOTE, REF, [first[0]])
                git("update-ref", "-d", "refs/heads/extra")
                git("hash-object", "-w", "--stdin", data=b"unreferenced")
                with self.assertRaisesRegex(cp.Rejected, "extra-object"):
                    cp.audit(root, REMOTE, REF, [first[0]])
