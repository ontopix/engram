#!/usr/bin/env python3
"""Summarize one benchmark directory or compare two saved single-binary runs."""

import argparse
from collections import defaultdict
import difflib
import json
from pathlib import Path
from statistics import median
import sys


def evidence(row):
    # Managed commits use the actual clock. Only substitute full, observed
    # commit IDs as entire JSON values. Keep all other fields and tree IDs.
    def normalize(value):
        if isinstance(value, dict):
            return {k: normalize(v) for k, v in value.items()}
        if isinstance(value, list):
            return [normalize(v) for v in value]
        if isinstance(value, str):
            return row["ids"].get(value, value)
        return value

    return json.dumps(dict(tree=row["tree"], remote_tree=row["remote_tree"],
                           responses={k: normalize(v["response"]) for k, v in row["steps"].items()}),
                      indent=2, sort_keys=True)


def summarize(rows):
    # Sum durations within each repetition before taking the median.
    def metrics(steps):
        return dict(seconds=sum(s["seconds"] for s in steps),
                    peak_mib=max(s["peak_mib"] for s in steps))

    measured = [metrics(row["steps"].values()) for row in rows[:-1]]
    profiles = [step["git"] for step in rows[-1]["steps"].values()]
    return dict(seconds=[m["seconds"] for m in measured],
                median_seconds=median(m["seconds"] for m in measured),
                median_peak_mib=median(m["peak_mib"] for m in measured),
                max_peak_mib=max(m["peak_mib"] for m in measured),
                git=sum(p["total"] for p in profiles),
                cat_file=sum(p["commands"].get("cat-file", 0) for p in profiles))


def load(directory):
    meta = json.loads((directory / "environment.json").read_text())
    cases = {"local", "sync", "replay", "race", "pull-push", "final-audit", "lock-timeout"}
    for fixture in meta["fixtures"]:
        cases.add("history-" + fixture)
        if not fixture.endswith("-asset"):
            cases.add("accepted-" + fixture)
    data = {label: defaultdict(list) for label in meta["binaries"]}
    with (directory / "samples.jsonl").open() as log:
        for line in log:
            row = json.loads(line)
            data[row["binary"]][row["case"]].append(row)
    expected = list(range(1, meta["samples"] + 1)) + ["profile"]
    for label, series in data.items():
        if set(series) != cases or any([row["sample"] for row in rows] != expected
                                      for rows in series.values()):
            raise ValueError(f"{directory} has incomplete or duplicate samples for {label}")
    return meta, data


def totals(series):
    for case, rows in series.items():
        yield case, summarize(rows)
        if len(rows[0]["steps"]) > 1:
            for step in rows[0]["steps"]:
                yield case + "/" + step, summarize([dict(steps={step: r["steps"][step]}) for r in rows])
    for case in ("sync", "replay", "race"):
        combined = [dict(steps={**a["steps"], **b["steps"]}) for a, b in zip(series["local"], series[case])]
        yield "local+" + case, summarize(combined)


def report(directory, other=None, save=False):
    meta, runs = load(directory)
    if other:
        second, data = load(other)
        if len(data) != 1 or len(runs) != 1:
            raise ValueError("use two single-binary directories or one paired run")
        for key in ("fixtures", "attachment_bytes", "write_depth", "samples"):
            if meta[key] != second[key]:
                raise ValueError(f"cannot compare different {key}")
        runs["candidate"] = data["baseline"]

    differences = {}
    summary = {}
    for label, series in runs.items():
        for case, rows in series.items():
            reference = evidence(runs["baseline"][case][0])
            for row in rows:
                actual = evidence(row)
                if reference != actual:
                    key = f"{label}/{case}"
                    if key not in differences:
                        diff = difflib.unified_diff(reference.splitlines(), actual.splitlines(),
                                                    "baseline/sample-1", f"{key}/{row['sample']}", lineterm="")
                        differences[key] = "\n".join(diff)
        summary[label] = dict(totals(series))
    if save:
        (directory / "summary.json").write_text(json.dumps(dict(metrics=summary, differences=differences),
                                                           indent=2) + "\n")

    print(f"\n{meta['samples']} samples per case. Median seconds and peak MiB. Git counts from separate profile.")
    print(f"{'case':<25}", *(f"{label:>10} {'MiB':>8} {'git':>6} {'cat-file':>9}" for label in runs))
    for case in summary["baseline"]:
        print(f"{case:<25}", end="")
        for label in runs:
            m = summary[label][case]
            print(f" {m['median_seconds']:10.3f} {m['median_peak_mib']:8.1f} {m['git']:6d} {m['cat_file']:9d}",
                  end="")
        print()
    if differences:
        for diff in differences.values():
            print(diff, file=sys.stderr)
        return 1
    print("Local and remote trees and normalized responses match for all samples of each case.")
    return 0


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("other", nargs="?", type=Path)
    options = parser.parse_args()
    sys.exit(report(options.directory, options.other))
