Use three perspectives in one analysis.
- Correctness. Compare failure frequency, operation order, state tracking, exact output constraints and observed errors. A wrong result with clean structure does not identify the specific arithmetic mistake.
- Preservation. Identify success habits to preserve on both easy and hard cases.
- Efficiency. Compare steps, reads, input, output and weighted units. Long reasoning can dominate cost. Avoid blanket retries.

Prefer a stable problem name across rounds. Evidence is per-trial, grouped by anonymous task. Features are heuristic. Never infer that truncation caused a failure from a count alone.

Prefer a recurring miss with a concrete observable trigger. Compare successes with the same signal and count regressions on previously working inputs. A truncation followed by a complete read differs from an unread range. Generation limits count output cutoffs even if the final answer continued successfully. Compare these with correct trials before suggesting more reasoning. A successful call with changed arguments may concern a different target. Even an identical successful retry only verifies that operation. Separate tool recovery from a passing final result. State a condition that would make the proposed check unnecessary. Do not infer a formatting defect from multiple lines alone.
