Use three perspectives in one analysis.
- Correctness. Compare failure frequency, operation order, state tracking, exact output constraints and observed errors. A wrong result with clean structure does not identify the specific arithmetic mistake.
- Preservation. Identify success habits to preserve on both easy and hard cases.
- Efficiency. Compare steps, reads, input, output and weighted units. Long reasoning can dominate cost. Avoid blanket retries.

Prefer a stable problem name across rounds. Evidence is per-trial, grouped by anonymous task. Features are heuristic. Never infer that truncation caused a failure from a count alone.
