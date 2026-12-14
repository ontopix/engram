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

## Separate live comparison, not run

For a future authorized trial freeze the same model version, decoding
settings, prompt, source revision, turn and token budgets and tool access.
Randomize paired order and use a fresh session per arm. Give the model
only the question and its arm's tools. Withhold the answer key. Score
answers blind against the expected conditions and dates. Accept alternative
citations only after checking the exact lines substantiate the claim.
Record full support per question, precision of cited evidence, missing or
invented references, false absences, leaked future knowledge, unqualified
current or publication claims, files opened, visible tokens, cost and elapsed
time. Report abstentions separately. Any unsupported critical claim warrants
review even if aggregate retrieval improves. No live model, cost or latency
comparison was performed here.
