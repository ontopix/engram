"""Generate, regenerate and cross-check synthetic draft.2 fixtures offline."""

import argparse
import json
from pathlib import Path
import resource
import sys

import git_samples
from primitives import Rejected, Unavailable, digest, require, sodium
from samples import Opaque, STORIES, TARGET, build, file_lines, framing, signers
from verify import Binding, Frame, MIB, PROFILE, hexdigits


HERE = Path(__file__).resolve().parent
CORPUS = HERE / "vectors.json"
SOURCE = {
    "base": "76ac8a1bc5683c789e54411a3a246e8dfbf8f0ee",
    "proposal_sha256": "7182ffbed888c602169ca7d8d3ed7995473b28baacf4b1350e3875d6192e04f1",
    "plan_sha256": "d03a212bc50a9e91334be8a339ad2120d7397fd8ea6014b395d24f47e875f53c",
}


def load(path):
    def unique(pairs):
        require(len(dict(pairs)) == len(pairs), "duplicate-key")
        return dict(pairs)

    with Path(path).open("rb") as file:
        data = file.read(2 * MIB + 1)
    if len(data) > 2 * MIB:
        raise Unavailable("fixture-budget")
    return json.loads(data.decode("ascii"), object_pairs_hook=unique)


def dump(obj):
    return (json.dumps(obj, indent=2, sort_keys=True, allow_nan=False) + "\n").encode()


def encode(frame):
    return dict(record=frame.record.decode(), signature=frame.signature.hex(),
                payload={name: data.hex() for name, data in frame.payload.items()},
                commit=frame.commit.decode(), oid=frame.oid, record_id=frame.record_id)


def decode(row):
    require(set(row) == {"record", "signature", "payload", "commit", "oid", "record_id"},
            "frame-fields")
    require(len(row["payload"]) <= 32, "file-count")
    blobs = {}
    for name, value in row["payload"].items():
        require(len(value) % 2 == 0, "hex")
        blobs[name] = hexdigits(value, len(value))
    return Frame(row["record"].encode("ascii"), hexdigits(row["signature"], 128), blobs,
                 row["commit"].encode("ascii"), row["oid"], row["record_id"])


def generate(detached=None):
    """Reuse only public keys and detached signatures, or sign from scratch."""
    lines = file_lines({"access.age": b"abc", "keys.age": b"xyz"})
    require(digest(lines) == TARGET, "target-example")
    result = dict(source=SOURCE, profile=PROFILE, mode="opaque-framing",
                  target_lines=lines.decode(), target=TARGET, stories={})
    if detached is None:
        with git_samples.repository("sha1") as git:
            result["generated_with"] = dict(git=git("--version").decode().strip(),
                                            libsodium=sodium().sodium_version_string().decode())
    else:
        result["generated_with"] = detached["generated_with"]
    for name, (_, inner, _, _) in STORIES.items():
        ranges = git_samples.ranges(inner)
        if detached is None:
            with signers() as (public, sign):
                values = build(name, public, sign, ranges, Opaque())
        else:
            saved = detached["stories"][name]
            public = {k: hexdigits(v, 64) for k, v in saved["signing_keys"].items()}

            def replay(role, i, raw):
                return hexdigits(saved["frames"][i]["signature"], 128)

            values = build(name, public, replay, ranges, Opaque())
        binding, frames, clear = values
        require(len(set(public.values())) == len(public), "independent-signers")
        report = framing(binding, frames, clear, ranges)
        sidecars = {}
        for i, raw in clear.items():
            body, sep, bundle = raw.partition(b"\n\n")
            sidecars[str(i + 1)] = (dict(header=(body + sep).decode(), bundle=bundle.hex())
                                    if sep else dict(directory=raw.decode()))
        result["stories"][name] = dict(
            channel=binding.channel, ref=binding.ref, outer=binding.outer, inner=inner,
            signing_keys={k: v.hex() for k, v in public.items()}, frames=list(map(encode, frames)),
            synthetic_plaintext=sidecars, expected=report)
    return result


def inputs(story):
    binding = Binding(story["channel"], story["ref"], story["outer"],
                      hexdigits(story["signing_keys"]["admin"], 64))
    clear = {}
    bundles = []
    for key, entry in sorted(story["synthetic_plaintext"].items(), key=lambda pair: int(pair[0])):
        i = int(key) - 1
        if "directory" in entry:
            clear[i] = entry["directory"].encode()
        else:
            bundle = bytes.fromhex(entry["bundle"])
            bundles.append((None, None, bundle))
            clear[i] = entry["header"].encode() + bundle
    return binding, clear, bundles


def compare(story, candidate):
    """Use only the harness's synthetic trust binding and known bundle bytes."""
    require(isinstance(candidate, list) and len(candidate) == len(story["frames"]), "length")
    binding, clear, bundles = inputs(story)
    frames = list(map(decode, candidate))
    require(framing(binding, frames, clear, bundles) == story["expected"], "observations")
    require(candidate == story["frames"], "different-bytes")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    for name in ("fresh", "regenerate", "check"):
        commands.add_parser(name)
    other = commands.add_parser("compare")
    other.add_argument("story", choices=list(STORIES))
    other.add_argument("file", type=Path)
    args = parser.parse_args()
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    if args.action == "fresh":
        sys.stdout.buffer.write(dump(generate()))
        return
    original = load(CORPUS)
    if args.action == "compare":
        compare(original["stories"][args.story], load(args.file))
        print("Exact synthetic framing match")
        return
    rebuilt = dump(generate(original))
    if args.action == "regenerate":
        sys.stdout.buffer.write(rebuilt)
        return
    require(rebuilt == dump(original) == CORPUS.read_bytes(), "regeneration")
    for story in original["stories"].values():
        compare(story, story["frames"])
    print("Reproduced both synthetic histories and the target. Opaque framing only.")


if __name__ == "__main__":
    try:
        main()
    except Rejected as error:
        sys.exit("Rejected: " + str(error))
    except (OSError, ValueError, TypeError, RecursionError, KeyError, IndexError, AttributeError):
        sys.exit("Rejected: fixture")
