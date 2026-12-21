---
name: record-reconciliation
description: Use for reconstructing state or computing exact results from versioned records, event histories, or joins with conditional filters.
---
1. Identify the requested point in time and whether each record is selected by its first, latest, or every matching occurrence. Reconstruct that timeline once before computing.
2. Apply conditional exclusions at the specified time, not globally. Preserve qualifying repeated occurrences unless aggregation requires one state per complete key.
3. If retrieval reports truncation, resume at the first omitted match and verify coverage before concluding.
4. Before aggregating, compare eligible identities with included identities in both directions. Check group assignment and each contribution's version separately from the total.
5. Keep simple requests direct. Match the requested format and avoid adding reconstruction work when no repeated updates or exclusions apply.
