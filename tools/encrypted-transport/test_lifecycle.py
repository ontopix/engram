"""Freshly signed negative transitions, possession, release and recovery."""

from contextlib import ExitStack
from dataclasses import replace
import re
import unittest

import git_samples
from lifecycle import Release, Review, consume
from primitives import Rejected, Signer, digest, verifies
from samples import (DEADLINE, EXPIRES, Opaque, Policy, build, directory, framing,
                     signers, text)
from vectors import CORPUS, inputs, load
from verify import Roles, audit, parse_record, walk


class SignedTransitions(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        stack = ExitStack()
        cls.addClassCleanup(stack.close)
        cls.public, sign = stack.enter_context(signers())
        cls.sign = staticmethod(sign)
        cls.reader = Signer()
        stack.callback(cls.reader.close)
        cls.lines = {}
        # Reuse known public bundle bytes as inputs, generate independent new
        # signatures and Git objects. No Go code or private fixture is needed.
        for name, story in load(CORPUS)["stories"].items():
            _, clear, _ = inputs(story)
            ranges = []
            for raw in clear.values():
                if raw.startswith(b"engram-data/"):
                    header, bundle = raw.split(b"\n\n", 1)
                    fields = dict(line.split(" ", 1) for line in header.decode().splitlines()[1:])
                    ranges.append((fields["base"], fields["tip"], bundle))
            binding, frames, clear = build(name, cls.public, sign, ranges, Opaque())
            git = stack.enter_context(git_samples.repository(binding.outer))
            cls.lines[name] = (binding, frames, clear, ranges, git)

    def alternative(self, name, sequence, changes, signer="admin", template=None):
        binding, frames, clear, ranges, git = self.lines[name]
        old = frames[(template or sequence) - 1]
        parent = frames[sequence - 2] if sequence > 1 else None
        values = dict(sequence=sequence, parent=parent.oid if parent else "-",
                      previous=parent.record_id if parent else "-")
        values.update(changes)
        raw = old.record
        for key, value in values.items():
            raw, count = re.subn(rb"(?m)^" + key.encode() + b" .+$",
                                 f"{key} {value}".encode(), raw)
            self.assertEqual(count, 1)
        if signer == "south":
            signature = self.reader.sign(raw)
            self.assertTrue(verifies(self.reader.public, raw, signature))
        else:
            signature = self.sign(signer, sequence, raw)
            self.assertTrue(verifies(self.public[signer], raw, signature))
        last = git_samples.frame(git, raw, signature, old.payload, values["parent"])
        return binding, frames[:sequence - 1] + [last], clear, ranges

    def test_multiple_supersessions(self):
        binding, frames, clear, ranges, _ = self.lines["handover"]
        report = framing(binding, frames, clear, ranges)
        self.assertTrue(all(r["pending"] for r in report[3:6]))
        self.assertEqual([r["epoch"] for r in report[3:7]], [1, 1, 1, 2])
        for prior in (3, 4):
            target = parse_record(frames[prior].record)["target"]
            with self.assertRaisesRegex(Rejected, "superseded"):
                framing(*self.alternative("handover", 6, {"target": target}))
        with self.assertRaisesRegex(Rejected, "policy-counters"):
            framing(*self.alternative("handover", 7, {"epoch": 1}))
        with self.assertRaisesRegex(Rejected, "target"):
            framing(*self.alternative("handover", 7, {"policy": frames[1].record_id}, template=2))

    def test_forbidden_edges_and_counters(self):
        policy = self.lines["worked"][1][1].record_id
        cases = [
            (1, 2, {}, "target"), (2, 1, {}, "genesis-replacement"),
            (3, 4, {}, "genesis-pair"), (4, 5, {}, "target"),
            (5, 6, {"revision": 1, "policy": policy}, "frozen"),
            (5, 5, {"revision": 3}, "policy-counters"),
            (5, 5, {"epoch": 3}, "policy-counters"),
            (8, 8, {"epoch": 1}, "context"),
            (9, 9, {"epoch": 1}, "active-counters"),
            (9, 9, {"revision": 2}, "active-counters"),
            (9, 9, {"policy": policy}, "link"),
            (9, 9, {"previous": "0"*64}, "link"),
            (9, 9, {"parent": "0"*64}, "link"),
        ]
        for seq, src, changes, category in cases:
            with self.subTest(seq=seq, src=src, field=list(changes)):
                args = self.alternative("worked", seq, changes, template=src)
                with self.assertRaisesRegex(Rejected, category):
                    framing(*args)

    def test_reader_admin_and_former_writer_cannot_publish(self):
        for name, seq, signer in (("worked", 6, "south"), ("worked", 6, "admin"),
                                  ("handover", 11, "north")):
            binding, frames, clear, ranges = self.alternative(name, seq, {}, signer)
            # P2 authorizes South only as a reader. A valid Ed25519 signature
            # from an extra signing key conveys no write authority.
            walk(frames, binding)
            with self.assertRaisesRegex(Rejected, "^writer$"):
                framing(binding, frames, clear, ranges)
        with self.assertRaisesRegex(Rejected, "administrator"):
            framing(*self.alternative("worked", 4, {}, "north"))

    def test_bad_later_admin_blocks_every_plaintext_callback(self):
        binding, frames, _, _ = self.alternative("worked", 8, {}, "east")
        def forbidden(*args):
            self.fail("decryption attempted before all administrator checks")
        with self.assertRaisesRegex(Rejected, "administrator"):
            audit(frames, binding, forbidden, forbidden, [])


class RoleHistory(unittest.TestCase):
    def setUp(self):
        self.public = {k: bytes.fromhex(v) for k, v in
                       load(CORPUS)["stories"]["worked"]["signing_keys"].items()}
        self.allowed = set(Opaque.recipients.values())
        self.roles = Roles(self.public["admin"], {1: "test-epoch1", 2: "test-epoch2",
                                                3: "test-epoch3"}, self.allowed)
        self.channel = "a"*32

    def apply(self, revision, policy, edit=None):
        raw = directory(self.channel, revision, policy, Opaque.recipients, self.public)
        r = dict(channel=self.channel, revision=revision, epoch=policy.epoch)
        self.roles.apply(edit(raw) if edit else raw, r)

    def test_removal_even_at_equal_count_requires_rotation(self):
        self.apply(1, Policy(1, reader="south"))
        for policy in (Policy(1), Policy(1, reader="east"), Policy(1, recovery="new-r")):
            with self.assertRaisesRegex(Rejected, "rotation"):
                self.apply(2, policy)
        self.apply(2, Policy(2, recovery="new-r"))
        self.apply(3, Policy(2, recovery="new-r"))
        for policy in (Policy(3), Policy(3, recovery="south"),
                       Policy(3, reader="south", recovery="new-r"),
                       Policy(3, reader="r", recovery="new-r")):
            with self.assertRaisesRegex(Rejected, "recipient-role"):
                self.apply(4, policy)

    def test_signing_keys_and_uninterrupted_grant(self):
        north = self.public["north"].hex().encode()
        def demote(raw):
            return raw.replace(b"writer " + north, b"reader -")
        with self.assertRaisesRegex(Rejected, "genesis-writer"):
            self.apply(1, Policy(1), demote)
        self.apply(1, Policy(1))
        self.apply(2, Policy(1), demote)
        self.assertFalse(self.roles.signing)
        self.apply(3, Policy(1), demote)
        with self.assertRaisesRegex(Rejected, "writer-owner"):
            self.apply(4, Policy(1))
        with self.assertRaisesRegex(Rejected, "writer-key"):
            self.apply(4, Policy(1), lambda raw: raw.replace(north, self.public["admin"].hex().encode()))
        self.apply(4, Policy(1), lambda raw: raw.replace(north, self.public["east"].hex().encode()))
        with self.assertRaisesRegex(Rejected, "writer-owner"):
            self.apply(5, Policy(2, writer="east"))

    def test_duplicate_and_maximum_members(self):
        key = self.public["north"].hex().encode()
        with self.assertRaisesRegex(Rejected, "writer-key"):
            self.apply(1, Policy(1, reader="south"),
                       lambda raw: raw.replace(b"reader -", b"writer " + key))
        others = [f"test-person{i}" for i in range(255)]
        self.allowed.update(others)
        def many(raw):
            head, writer = raw.split(b"members 1\n")
            rows = [writer] + [f"member {p} reader -\n".encode() for p in others]
            rows.sort(key=lambda line: digest(line.split()[1]))
            return head + b"members 256\n" + b"".join(rows)
        self.apply(1, Policy(1), many)
        self.assertEqual(len(self.roles.current), 257)


class ProofAndDelivery(unittest.TestCase):
    def test_exact_proof_expiry_mixing_and_replay(self):
        signer = Signer()
        self.addCleanup(signer.close)
        for role in ("reader", "writer", "recovery"):
            writer = signer.public if role == "writer" else None
            fingerprint = digest(writer) if writer else "-"
            raw = text("engram-enrollment/v1-draft.2", "channel " + "a"*32, "policy -",
                       "role " + role, "recipient " + digest(b"test-east"),
                       "writer " + fingerprint, "expires 700", "nonce " + "1"*64)
            line = text("engram-proof/v1-draft.2 " + digest(raw))
            reply = line + (signer.sign(line) if writer else b"")
            used = set()
            def check(c=raw, r=reply, issued=100, now=699, recipient="test-east"):
                consume(c, r, "a"*32, "-", role, recipient, writer, issued, now, used)
            for args in (dict(now=700), dict(issued=99), dict(r=reply+b"x"),
                         dict(recipient="test-south"), dict(r=reply[:-1]),
                         dict(r=reply.replace(b"draft.2", b"draft.1")),
                         dict(c=raw.replace(b"draft.2", b"draft.1"))):
                with self.assertRaises(Rejected):
                    check(**args)
            self.assertFalse(used)
            check()
            with self.assertRaisesRegex(Rejected, "proof-replay"):
                check()

    def test_dispatch_is_separate_from_historical_validity(self):
        story = load(CORPUS)["stories"]["worked"]
        frames = story["frames"]
        reviewed = Review(frames[2]["oid"], frames[3]["oid"],
                          parse_record(frames[3]["record"].encode())["target"],
                          frames[4]["oid"], ("north", "south", "r"), 1,
                          DEADLINE, EXPIRES, "north")
        phase = Release(reviewed)
        a = reviewed.authorization
        with self.assertRaises(Rejected):
            phase.dispatch(a, reviewed, 1, True, True)
        with self.assertRaises(Rejected):
            phase.pin("competing", a, reviewed.target)
        phase.pin(reviewed.parent, a, reviewed.target)
        for args in ((a, reviewed, DEADLINE, True, True), (a, reviewed, 1, True, False),
                     (a, reviewed, 1, False, True), ("other", reviewed, 1, True, True),
                     (a, replace(reviewed, recipients=("r",)), 1, True, True)):
            with self.assertRaisesRegex(Rejected, "release"):
                phase.dispatch(*args)
        self.assertFalse(phase.exposed)
        phase.dispatch(a, reviewed, DEADLINE-1, True, True)
        with self.assertRaisesRegex(Rejected, "unresolved"):
            phase.reconcile(a, False)
        with self.assertRaisesRegex(Rejected, "release"):
            phase.dispatch(a, reviewed, 1, True, True)
        phase.reconcile(a, True)
        self.assertEqual(phase.state, "requires-supersession")
        self.assertIn(("south", 1), phase.exposed)
        next_review = replace(reviewed, parent=a, target="new", epoch=2,
                              recipients=("north", "r"), authorization="next", result="new-P")
        for candidate, key in ((replace(next_review, epoch=1), "fresh"),
                               (replace(next_review, recipients=reviewed.recipients), "fresh"),
                               (next_review, "discarded")):
            with self.assertRaisesRegex(Rejected, "replacement"):
                phase.prepare_replacement(candidate, 1, {"south"}, {"discarded"}, key)
        successor = phase.prepare_replacement(next_review, 1, {"south"}, {"discarded"}, "fresh")
        self.assertIn(("south", 1), successor.exposed)
        self.assertEqual(successor.state, "reviewed")

    def test_genesis_loss_and_incoming_custody(self):
        for genesis in (True, False):
            review = Review("-" if genesis else "old", "A", "target", "D1" if genesis else "P",
                            ("new-r", "east"), 1 if genesis else 3, 10, 20, "new-r")
            phase = Release(review)
            phase.pin(review.parent, "A", "target")
            phase.dispatch("A", review, 1, True, True)
            if genesis:
                phase.reconcile("A", True)
                self.assertEqual(phase.state, "abandon-channel")
                continue
            phase.reconcile("P", True)
            for who, result in (("r", "P"), ("new-r", "A")):
                with self.assertRaises(Rejected):
                    phase.confirm(who, result)
            self.assertEqual(phase.state, "awaiting-verifier")
            phase.confirm("new-r", "P")
            self.assertEqual(phase.state, "confirmed")
            with self.assertRaises(Rejected):
                phase.confirm("new-r", "P")
