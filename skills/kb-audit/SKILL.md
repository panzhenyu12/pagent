---
name: kb-audit
description: Audit Markdown knowledge base docs (auth.md, deploy.md) and output a standardized operational readiness report with exact file:line citations.
---

# Knowledge Base Audit Skill

Follow this exact procedure when asked to audit or review operational docs in the workspace:

1. **Locate index**: Use `read_file` on `docs/kb/INDEX.md` (or `INDEX.md` if root is already `docs/kb`) to list all documented topics.
2. **Verify auth baseline**: Read `auth.md` and check:
   - Access Token & Refresh Token TTLs
   - `auth_gateway_timeout` (prod vs load-test)
   - `auth_retry_max_attempts` and non-retryable status codes (`401`/`403`)
3. **Verify deploy baseline**: Read `deploy.md` and check:
   - Service port, health check path, and metrics port
   - Canary rollout stages and automatic rollback thresholds
   - Emergency rollback command
4. **Output format**: Return a concise Markdown table with columns `Check Item | Value | Source (file:line)` followed by a 1-line verdict starting with `[KB-AUDIT PASS]` or `[KB-AUDIT WARN]`.
