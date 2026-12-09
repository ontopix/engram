---
description: "Conformance fixture snapshot for isolated validator cases."
catalog: none
---
# Conformance fixture

This map deliberately suppresses its generated catalog so individual cases
can add root-level records without introducing an unrelated E405 finding.
Its routines region is independent of that choice.

<!-- engram:routines -->
- daily-journal — `17 2 * * *` UTC — Proposes a grounded daily journal update from the authorized sources.
- sweep-10 — `0 4 * * 1-5` UTC — Sweeps the tenth partition.
- sweep-2 — `*/15 0-6 1,15 * *` UTC — Reviews &lt;closed&gt; weeks &amp; \[open\] items\_ with \*care\* and \`ticks\`.
<!-- /engram:routines -->
