"""Independent draft.2 byte and history checks for small synthetic transcripts."""

from dataclasses import dataclass
import hashlib
import re

from primitives import Rejected, Unavailable, digest, point, require, verifies


PROFILE = "engram-encrypted-git/v1-draft.2"
KIB = 1024
MIB = 1024 * KIB
CONTROL = 2 * MIB
PART = 32 * MIB
MAX_INT = (1 << 63) - 1
OID = {"sha1": 40, "sha256": 64}
RECORD = ("channel ref outer sequence parent previous kind revision epoch "
          "policy target deadline files")
IDENT = b"Engram <transport@example.invalid> 946684800 +0000\n"


def number(value, limit=MAX_INT):
    require(re.fullmatch(r"0|[1-9][0-9]{0,18}", value) and int(value) <= limit, "integer")
    return int(value)


def hexdigits(value, size):
    require(len(value) == size and re.fullmatch("[0-9a-f]+", value), "hex")
    return bytes.fromhex(value)


def refname(value):
    require(len(value) <= 2048 and len(value) % 2 == 0, "ref")
    raw = hexdigits(value, len(value))
    try:
        name = raw.decode("utf8")
    except UnicodeError:
        raise Rejected("ref") from None
    require(name.startswith("refs/heads/") and not name.endswith(".")
            and ".." not in name and "@{" not in name
            and not re.search(r"[\x00-\x20\x7f~^:?*\[\\]", name)
            and all(s and not s.startswith(".") and not s.endswith(".lock")
                    for s in name.split("/")), "ref")
    return name


def fields(raw, limit, domain, names, repeat=None, arity=0):
    require(0 < len(raw) <= limit, "text-size")
    require(raw.endswith(b"\n") and re.fullmatch(rb"[\x20-\x7e\n]+", raw), "ascii")
    keys = names.split()
    max_rows = {None: 0, "file": 32, "member": 256, "key": 4096, "bundle": 1}[repeat]
    require(raw.count(b"\n") <= 1 + len(keys) + max_rows, "fields")
    lines = raw[:-1].decode("ascii").split("\n")
    require(lines[0] == domain, "domain")
    require(len(lines) >= len(keys) + 1, "fields")
    result = {}
    for key, line in zip(keys, lines[1:]):
        pair = line.split(" ")
        require(len(pair) == 2 and pair[0] == key and pair[1], "fields")
        result[key] = pair[1]
    rows = []
    for line in lines[1 + len(keys):]:
        row = line.split(" ")
        require(row[0] == repeat and len(row) == arity + 1 and all(row), "fields")
        rows.append(row[1:])
    return result, rows


def parse_record(raw):
    r, rows = fields(raw, 64 * KIB, PROFILE, RECORD, "file", 3)
    hexdigits(r["channel"], 32)
    refname(r["ref"])
    require(r["outer"] in OID, "outer")
    for key, limit in (("sequence", MAX_INT), ("revision", MAX_INT),
                       ("epoch", 4096), ("files", 32)):
        r[key] = number(r[key], limit)
    require(r["sequence"] > 0, "sequence")
    for key in ("parent", "previous", "policy", "target"):
        if r[key] != "-":
            hexdigits(r[key], OID[r["outer"]] if key == "parent" else 64)
    require(r["files"] == len(rows), "file-count")
    kind = r["kind"]
    require(kind in ("authorize", "policy", "data"), "kind")
    if kind == "authorize":
        require(not rows and r["target"] != "-" and r["deadline"] != "-", "authorization")
        r["deadline"] = number(r["deadline"])
    else:
        require(r["target"] == r["deadline"] == "-", "inactive-fields")
        if kind == "policy":
            require([v[0] for v in rows] == ["access.age", "keys.age"], "policy-files")
        else:
            require(rows, "data-files")
    files = {}
    for i, (path, length, sha) in enumerate(rows):
        hexdigits(sha, 64)
        size = number(length, CONTROL if kind == "policy" else PART)
        require(size > 0, "empty-blob")
        if kind == "data":
            require(path == f"parts/{i:08d}" and (i == len(rows) - 1 or size == PART),
                    "part-layout")
        files[path] = (size, sha)
    r["manifest"] = files
    if kind == "policy":
        # Hash the original two lines only after checking their complete grammar.
        r["commitment"] = digest(b"\n".join(raw.split(b"\n")[-3:]))
    return r


@dataclass(frozen=True)
class Binding:
    channel: str
    ref: str
    outer: str
    admin: bytes


@dataclass(frozen=True)
class Frame:
    record: bytes
    signature: bytes
    payload: dict
    commit: bytes
    oid: str
    record_id: str


def check_git(frame, outer, parent):
    """Reconstruct the only permitted raw tree and commit, independent of Git."""
    def object_id(kind, data):
        prefix = f"{kind} {len(data)}\0".encode()
        h = hashlib.new(outer, prefix)
        h.update(data)
        return h.digest()

    def tree(entries):
        return object_id("tree", b"".join(mode + b" " + name.encode() + b"\0" + oid
                                         for name, (mode, oid) in sorted(entries.items())))

    root, parts = {}, {}
    for path, data in dict(frame.payload, record=frame.record, signature=frame.signature).items():
        target = parts if path.startswith("parts/") else root
        target[path.split("/")[-1]] = (b"100644", object_id("blob", data))
    if parts:
        root["parts"] = (b"40000", tree(parts))
    expected = b"tree " + tree(root).hex().encode() + b"\n"
    if parent != "-":
        expected += b"parent " + parent.encode() + b"\n"
    expected += b"author " + IDENT + b"committer " + IDENT + b"\nEngram encrypted transport\n"
    require(frame.commit == expected, "raw-commit")
    require(object_id("commit", expected).hex() == frame.oid, "commit-id")


def walk(frames, binding):
    """Check all public bytes and administrator signatures before looking inside."""
    if len(frames) > 128:
        raise Unavailable("chain-budget")
    require(frames, "missing-genesis")
    point(binding.admin)
    parent = previous = policy = "-"
    revision = epoch = 0
    pending = None
    superseded = set()
    parsed = []
    for sequence, frame in enumerate(frames, 1):
        r = parse_record(frame.record)
        require((r["channel"], r["ref"], r["outer"]) ==
                (binding.channel, binding.ref.encode().hex(), binding.outer), "binding")
        require((r["sequence"], r["parent"], r["previous"], r["policy"]) ==
                (sequence, parent, previous, policy), "link")
        require(len(frame.signature) == 64, "signature-size")
        require(frame.record_id == digest(frame.record + frame.signature), "record-id")
        require(frame.payload.keys() == r["manifest"].keys(), "tree-files")
        for path, (size, sha) in r["manifest"].items():
            data = frame.payload[path]
            require(len(data) == size and digest(data) == sha, "blob")
        check_git(frame, binding.outer, parent)
        kind = r["kind"]
        if kind != "data":
            require(verifies(binding.admin, frame.record, frame.signature), "administrator")
        if sequence == 3:
            require(kind == "data", "genesis-pair")
        if kind == "policy":
            require(pending and pending == r["commitment"], "target")
            retained = epoch > 0 and r["epoch"] == epoch and not parsed[-1]["replacement"]
            require(r["revision"] == revision + 1 and (r["epoch"] == epoch + 1 or retained),
                    "policy-counters")
            revision, epoch, policy = r["revision"], r["epoch"], frame.record_id
            pending = None
        else:
            require((r["revision"], r["epoch"]) == (revision, epoch), "active-counters")
            if kind == "authorize":
                r["replacement"] = pending is not None
                if pending:
                    require(revision > 0, "genesis-replacement")
                    superseded.add(pending)
                require(r["target"] not in superseded, "superseded")
                pending = r["target"]
            else:
                require(revision and not pending, "frozen")
        parsed.append(r)
        parent, previous = frame.oid, frame.record_id
    require(len(parsed) != 2, "genesis-pair")
    return parsed


def context(r, obj):
    require(obj["channel"] == r["channel"] and number(obj["revision"]) == r["revision"]
            and number(obj["epoch"], 4096) == r["epoch"], "context")


def keyring(raw, r, derive):
    k, rows = fields(raw, CONTROL, "engram-keyring/v1-draft.2", "channel revision epoch",
                     "key", 2)
    context(r, k)
    require(0 < len(rows) == r["epoch"], "key-count")
    recipients = {}
    for i, (index, identity) in enumerate(rows, 1):
        require(number(index) == i and identity == identity.upper(), "key-order")
        recipients[i] = derive(identity)
    require(len(set(recipients.values())) == len(rows), "duplicate-epoch")
    return recipients


class Roles:
    def __init__(self, administrator, epochs, allowed):
        self.administrator = administrator
        self.epochs = epochs
        self.allowed = allowed
        self.current = {}
        self.signing = {}
        self.retired = set()
        self.epoch = 0
        self.expiry = None

    def apply(self, raw, r):
        a, rows = fields(raw, CONTROL, "engram-access/v1-draft.2",
                         "channel revision epoch recipient expires recovery members", "member", 3)
        context(r, a)
        require(len(rows) == number(a["members"], 256), "member-count")
        require(self.epochs.get(r["epoch"]) == a["recipient"], "epoch-key")
        expiry = number(a["expires"])
        current = {a["recovery"]: "recovery"}
        writers = {}
        last = ""
        for member, role, key in rows:
            fp = digest(member.encode())
            require(fp > last and member not in current, "recipient-order")
            last = fp
            current[member] = "member"
            if role == "reader":
                require(key == "-", "reader-key")
            else:
                require(role == "writer", "role")
                pub = point(hexdigits(key, 64))
                require(pub != self.administrator and pub not in writers, "writer-key")
                writers[pub] = member
        require(r["revision"] > 1 or writers, "genesis-writer")
        for recipient, role in current.items():
            require(recipient in self.allowed and recipient == recipient.lower()
                    and recipient not in self.epochs.values() and recipient not in self.retired
                    and self.current.get(recipient, role) == role, "recipient-role")
        for key, owner in writers.items():
            require(key not in self.retired and self.signing.get(key, owner) == owner,
                    "writer-owner")
        removed = self.current.keys() - current.keys()
        if removed:
            require(r["epoch"] == self.epoch + 1, "rotation")
        self.retired.update(removed)
        self.retired.update(self.signing.keys() - writers.keys())
        self.current, self.signing = current, writers
        self.epoch, self.expiry = r["epoch"], expiry


def bundle_header(bundle, fmt, base, tip):
    header, separator, pack = bundle.partition(b"\n\n")
    lines = header.split(b"\n")
    require(separator and lines[:2] == [b"# v3 git bundle", b"@object-format=" + fmt.encode()]
            and lines[-1] == tip.encode() + b" refs/heads/engram", "bundle-ref")
    if base == "-":
        require(len(lines) == 3, "full")
    else:
        require(len(lines) == 4 and lines[2].split(b" ", 1)[0] == b"-" + base.encode(),
                "prerequisite")
    width = OID[fmt] // 2
    require(len(pack) >= 12 + width and pack.startswith(b"PACK") and
            hashlib.new(fmt, pack[:-width]).digest() == pack[-width:], "pack")


def data_header(raw, r, writer, inner, base, operations, expected_bundle):
    require(len(raw) <= len(expected_bundle) + 4 * KIB, "package-size")
    header, separator, bundle = raw.partition(b"\n\n")
    require(separator and len(header) + 2 <= 4 * KIB, "header-size")
    lines, rows = fields(header + b"\n", 4 * KIB, "engram-data/v1-draft.2",
                         "channel policy writer operation inner base tip", "bundle", 2)
    require(lines["channel"] == r["channel"] and lines["policy"] == r["policy"]
            and lines["writer"] == digest(writer), "data-context")
    op = lines["operation"]
    hexdigits(op, 32)
    require(op not in operations, "operation")
    fmt, tip = lines["inner"], lines["tip"]
    require(fmt in OID and inner in (None, fmt) and lines["base"] == base and tip != base,
            "inner-link")
    hexdigits(tip, OID[fmt])
    require(len(rows) == 1 and number(rows[0][0], 32 * PART) == len(bundle)
            and rows[0][1] == digest(bundle), "bundle-digest")
    bundle_header(bundle, fmt, base, tip)
    # This harness accepts only independently generated, known synthetic ranges.
    require(bundle == expected_bundle, "unknown-bundle")
    operations.add(op)
    return fmt, tip


def audit(frames, binding, open_policy, open_data, ranges):
    """Return synthetic observations only after a complete two-pass verification.

    open_policy receives the verified outer sequence and supplies public epoch
    recipients, allowed synthetic identities and a directory reader. open_data
    is called only after a unique active writer has verified.
    """
    parsed = walk(frames, binding)
    if len(parsed) > 1:
        epochs, allowed, directory = open_policy(parsed)
        require(set(epochs) == set(range(1, parsed[-1]["epoch"] + 1)) and
                len(set(epochs.values())) == len(epochs), "epoch-set")
        roles = Roles(binding.admin, epochs, allowed)
        for i, r in enumerate(parsed):
            if r["kind"] == "policy":
                roles.apply(directory(i), r)
                r["writers"] = tuple(roles.signing)
                r["access"] = sorted(roles.current)
    inner, tip, active, access = None, "-", "-", []
    writers, report, operations = (), [], set()
    for i, (frame, r) in enumerate(zip(frames, parsed)):
        if r["kind"] == "policy":
            active, writers, access = frame.record_id, r["writers"], r["access"]
        if r["kind"] == "data":
            matches = [k for k in writers if verifies(k, frame.record, frame.signature)]
            require(len(matches) == 1, "writer")
            require(len(operations) < len(ranges), "unknown-range")
            inner, tip = data_header(open_data(i), r, matches[0], inner, tip, operations,
                                     ranges[len(operations)])
        report.append(dict(active=active, access=access, inner_tip=tip, epoch=r["epoch"],
                           revision=r["revision"], pending=r["kind"] == "authorize"))
    return report
