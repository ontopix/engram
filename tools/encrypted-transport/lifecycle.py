"""Section 6 test oracles. These never confer authority or persist evidence."""

from dataclasses import dataclass

from primitives import digest, point, require, verifies
from verify import MAX_INT, fields, hexdigits, number


def consume(challenge, response, channel, policy, role, recipient, writer,
            issued, now, consumed):
    """Single-threaded synthetic possession check with a caller-owned replay set."""
    c, _ = fields(challenge, 4096, "engram-enrollment/v1-draft.2",
                  "channel policy role recipient writer expires nonce")
    hexdigits(c["channel"], 32)
    hexdigits(c["nonce"], 64)
    if c["policy"] != "-":
        hexdigits(c["policy"], 64)
    require(c["channel"] == channel and c["policy"] == policy and c["role"] == role
            and role in ("reader", "writer", "recovery")
            and c["recipient"] == digest(recipient.encode("ascii")), "proof-context")
    require((role == "writer") == (writer is not None), "proof-role")
    expected = "-" if writer is None else digest(point(writer))
    require(c["writer"] == expected, "proof-key")
    expires = number(c["expires"])
    require(0 <= issued <= now < expires <= issued + 600, "proof-time")
    require(c["nonce"] not in consumed, "proof-replay")
    line = b"engram-proof/v1-draft.2 " + digest(challenge).encode() + b"\n"
    require(response.startswith(line), "proof-line")
    if writer is None:
        require(response == line, "proof-extra")
    else:
        require(verifies(writer, line, response[len(line):]), "proof-signature")
    consumed.add(c["nonce"])


@dataclass(frozen=True)
class Review:
    """Synthetic private evidence bound to one exact attempted change."""
    parent: str
    authorization: str
    target: str
    result: str
    recipients: tuple
    epoch: int
    deadline: int
    expires: int
    verifier: str


class Release:
    """Exercise phase boundaries independently of historical signature validity."""

    def __init__(self, review):
        require(0 < review.epoch <= 4096 and 0 < len(review.recipients) <= 257
                and len(set(review.recipients)) == len(review.recipients)
                and 0 <= review.deadline <= MAX_INT and 0 <= review.expires <= MAX_INT,
                "review")
        self.review = review
        self.state = "reviewed"
        self.exposed = set()

    def pin(self, observed_parent, observed_a, target):
        r = self.review
        require(self.state == "reviewed" and (observed_parent, observed_a, target) ==
                (r.parent, r.authorization, r.target), "pin")
        self.state = "pending"

    def dispatch(self, independent_a, reviewed, now, proof, recorded):
        r = self.review
        require(self.state == "pending" and reviewed == r and independent_a == r.authorization
                and proof and recorded and 0 <= now < min(r.deadline, r.expires), "release")
        self.exposed.update((member, e) for member in r.recipients for e in range(1, r.epoch + 1))
        self.state = "uncertain"

    def reconcile(self, independent_head, transfers_closed):
        r = self.review
        require(self.state == "uncertain" and transfers_closed and
                independent_head in (r.authorization, r.result), "unresolved")
        if independent_head == r.result:
            self.state = "awaiting-verifier"
        elif r.parent == "-":
            self.state = "abandon-channel"
        else:
            self.state = "requires-supersession"

    def prepare_replacement(self, next_review, previous_epoch, excluded, retired_keys, new_key):
        # Only the local reviewer knows the abandoned recipients and keys.
        # The public chain can enforce target retirement and rotation alone.
        require(self.state == "requires-supersession"
                and next_review.parent == self.review.authorization
                and next_review.target != self.review.target
                and next_review.epoch == previous_epoch + 1
                and not (set(next_review.recipients) & excluded)
                and new_key not in retired_keys, "replacement")
        successor = Release(next_review)
        successor.exposed.update(self.exposed)
        return successor

    def confirm(self, verifier, audited_result):
        r = self.review
        require(self.state == "awaiting-verifier" and verifier == r.verifier
                and verifier in r.recipients and audited_result == r.result, "handover")
        self.state = "confirmed"
