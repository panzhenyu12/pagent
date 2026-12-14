---
name: go-review
description: Review Go packages in this repository for race conditions, error wrapping, Prefix Cache ordering stability, and path traversal safety.
---

# Go Engineering Review Skill

When asked to review Go code in this workspace:

1. **Inspect changed or target files** using `rg_search` and `read_file`.
2. **Check 4 mandatory invariants**:
   - No nondeterministic Go `map` iteration when serializing LLM tools or prompts (Prefix Cache protection).
   - Every user-provided file path goes through `resolveSafePath` before disk access.
   - Goroutines write only to disjoint indices or synchronize with mutexes (race-free).
   - Errors are wrapped with `%w` or structured JSON without silently swallowing context cancellation.
3. **Run verification** with `exec`: `go vet ./... && go test -race ./...`.
4. **Report**: Summarize findings by severity (`High` / `Medium` / `Low`) with exact `file:line` references and verification results.
