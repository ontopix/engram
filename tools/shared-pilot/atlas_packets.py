"""Create paired, answer-free evidence packets for the synthetic Atlas questions."""
import argparse
import json
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parents[2]
STORE = ROOT / "examples" / "journal"
CASES = ROOT / "examples/integrations/generic-json/reader/atlas.json"
LIMIT = 5
BUDGET = 65536


def literal(terms):
    lines, records = 0, []
    for path in sorted(STORE.rglob("*.md")):
        name = path.relative_to(STORE)
        if path.name == "README.md" or ".engram" in name.parts:
            continue
        raw = path.read_text()
        hits = sum(any(term.lower() in line.lower() for term in terms) for line in raw.splitlines())
        if hits:
            records.append(dict(path=name.as_posix(), content=raw))
        lines += hits
        if lines >= 80 or len(records) >= LIMIT:
            break
    return records


def prepare(reader, directory):
    groups = {"literal": [], "ranked": []}
    for number, case in enumerate(json.loads(CASES.read_text()), 1):
        terms = case["query"], case["reformulation"]
        result = json.loads(subprocess.check_output(
            [reader, "-dir", STORE, "-store", "atlas", "-query", terms[0],
             "-reformulation", terms[1], "-limit", str(LIMIT), "-bytes", str(BUDGET)]))
        ranked = [dict(path=row["path"], content=(STORE / row["path"]).read_text())
                  for row in result["evidence"]]
        for group, records in (("literal", literal(terms)), ("ranked", ranked)):
            if len(records) > LIMIT or sum(len(r["content"].encode()) for r in records) > BUDGET:
                raise ValueError(f"case {number} exceeds the common budget")
            groups[group].append(dict(number=number, question=case["question"], records=records))
    for group, packets in groups.items():
        dest = directory / group
        dest.mkdir(parents=True)
        for packet in packets:
            (dest / f'{packet["number"]:02d}.json').write_text(json.dumps(packet, ensure_ascii=False) + "\n")
        print(group, sum(p.stat().st_size for p in dest.glob("*.json")), "bytes")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("reader", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    prepare(args.reader.resolve(), args.output)
