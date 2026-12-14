# Atlas retrieval evaluation

From the repository root in a trusted source checkout with Go dependencies
cached, run the offline evaluation.

```sh
./examples/integrations/generic-json/reader/evaluate.sh
```

The executable runs only this package's tests. The ten frozen cases in
`atlas.json` include the question, both original search phrases, a reference
answer, disqualifying errors, the required daily dates, observed identifiers
and a supporting review for orientation. The tests read the fictional
[Atlas snapshot](../../../journal/README.md) directly. They also create
temporary synthetic exports. Nothing is initialized, published or sent to a
model.

## Measured on the snapshot at ff73c40

The literal baseline reconstructs the original experiment locally for these
ASCII terms and paths. Scan records in byte-sorted path order, count each
matching line once for either phrase, stop after 80 lines and deduplicate
paths in encounter order. The reader uses the same pairs, five records and a
65,536-byte content allowance per query. No extra translations or hand-picked
seed paths enter the ten-case score. Numbers below are one-based ranks of
**all** required daily records in the order listed. A dash means the path
did not appear.

| Question | Required days in 2026 | Literal | Reader |
| --- | --- | --- | --- |
| Rejection events vs. records | Oct 6, 9 | 1, 2 | 2, 1 |
| Locale hypothesis | Oct 7, 8 | 1, 2 | 2, 1 |
| Expansion reversal | Oct 14, 16 | 1, 2 | 2, 1 |
| Timeout and later trace | Oct 15, 20 | 3, 5 | 2, 1 |
| Archive gap | Oct 19 | 1 | 1 |
| Retry requirements and regression | Oct 20, 22 | 4, 6 | 4, 3 |
| Authorization and completion | Oct 23, 26 | 4, 6 | 2, 1 |
| Sender change applied | Oct 28, 29, 30 | 3, 4, — | 1, 2, 5 |
| Queue inspection | Oct 31 | 2 | 1 |
| Sixth team | Nov 1 | 1 | 1 |

All required paths appeared in the first five for **7/10** literal searches
and **10/10** reader searches. The literal display contained all required
paths for 9/10. The reader returned **18/18** required daily bodies with the
expected source identifiers present in both the record and fixture inventory.
The ten reader responses contained **166,132** raw content bytes combined,
counting each schema once per query and including maps and pins. JSON framing
and duplicated metadata cost extra. This is a path and source-presence test
on a small known corpus used to tune ranking. The result gives no estimate
of answer accuracy, source entailment or performance on unseen stores.

The diagnostic pass checks 40 records. The 34 daily entries contain 42
mentions of 39 distinct fixture IDs. October 18 is missing from both the
week and the month. The week ending October 18 also merits a late-evidence
check for the October 15 event recorded on October 20. Both facts are
already discussed in the example.

Additional deterministic checks exercise the following boundaries.

| Scenario | Expected behavior |
| --- | --- |
| Spanish phrases alone, then English alternatives | No absence claim on zero hits. Both October 6 and 9 appear after adding the two English terms. |
| October 18 cutoff | The test constructs a dated export from available fixture rows and daily blocks. It excludes later appends, retrospective reviews and future-bearing maps. The outcome remains unknown. The final October 15 file contains the later trace. |
| Two-result cap | October 30 falls outside the displayed results and truncation is explicit. |
| Reused project and person names, alias, local change | Separate host-provided labels and contents per export. An alias finds the owner and linked project. A supplied SHA alone never proves publication. |
| Revocation, forks and cycles | Exact lookup stays local to the reference. A current check surfaces the successor chain even without matching terms. Editorial checks flag ambiguous forks and cycles. |
| Hidden pins, missing entry ID, same slug in sibling scopes | Pins precede dependent content. Bad citations are flagged. An unreviewed local schema remains opaque. |

These isolated fixtures test retrieval and host labels. Actual remote
observation, Git export integrity and publication races belong to the
host integration tests.

## Live paired trial on 2026-12-14

Two fresh Codex sessions using the same model (`gpt-6.3-astra`) each received
ten independent questions, one JSON file per question. Each saw the same
two-term retrieval setup, with up to five complete records and 65,536 content
bytes per question. Only the resulting question and record packets were
visible to the model. The answer key was withheld. The two arms differed
only in selection and order of records. This isolates answer support after
retrieval. It does not evaluate how agents choose search terms.

| Observation | Literal | Ranked |
| --- | ---: | ---: |
| Answers citing every required daily source | 7/10 | 10/10 |
| Required source IDs cited | 15/18 | 18/18 |
| Cited IDs missing from the question's evidence | 0/19 | 0/26 |
| Serialized input bytes, ten packets | 49,373 | 45,010 |
| Session-reported elapsed seconds | 45.20 | 37.09 |

The literal arm withheld the dates of the regression tests and rollout.
It relied on the monthly review for the sender correction. Its wording that
the daily record was absent was too broad. That file exists outside the
packet. The ranked arm cited the daily sources for all three answers.
Both treated the missing October 18 archive as a coverage gap, kept October
19 distinct from the later approval and declined to infer a sixth team's
authorization. No publication claim was supported or needed.

Use [atlas_packets.py](../../../../tools/shared-pilot/atlas_packets.py) with
the trusted reader executable and a new output directory to reproduce the
packets. For each directory, ask a fresh session to answer each question using
only its corresponding records, in at most 45 words with up to five matching
ATLAS IDs. Count all required IDs, check every cited ID against that packet
and assess scope and timing against `atlas.json`. This is one run per arm.
One session saw all ten questions in its arm. The times include agent overhead.
Token counts and monetary cost were unavailable. These results establish
fixture coverage and do not estimate general model accuracy or latency.
