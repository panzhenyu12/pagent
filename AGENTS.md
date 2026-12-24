# pagent Project Rules

## Repository & Secrets Hygiene
- `02-agent/pagent` is a standalone git repo (`origin -> https://github.com/panzhenyu12/pagent.git`), gitignored by parent `llmstudy`. Never commit `pagent` files into `llmstudy`.
- Never commit `.env`, `bin/`, `.artifacts/`, or temporary `review.md`. Never print raw API keys to stdout.

## Go SDK & Gateway Compatibility Guardrails
- **OpenAI Responses API (`openai_responses.go`)**: Non-`api.openai.com` gateways may reject `previous_response_id` over HTTP — default `DisableChaining=true` for custom `BaseURL` and preserve runtime fallback to full Canonical History replay.
- **SSE Keep-Alive Middleware (`sse_middleware.go`)**: Keep `sseKeepAliveSanitizer()` attached to `openai-go` clients so reverse-proxy `: keep-alive` SSE comment blocks do not break `ssestream` JSON decoding.
- **SDK Union Tests**: `openai-go` `respjson` union helpers (e.g. `AsFunctionCall()`) read raw JSON payloads; always construct response fixtures via `json.Unmarshal` of realistic JSON rather than bare struct literals.
- **Sandbox-Safe Tests**: Prefer in-memory `http.RoundTripper` (`httptest.NewRecorder`) over binding TCP loopback ports (`httptest.NewServer`) so `go test -race ./...` passes in offline/no-network sandboxes.
- **Prefix Cache Stability**: Never iterate Go `map` directly when building LLM tool specs, skill prompt sections, or MCP tool registrations — always sort or maintain explicit slice order.

## Guard Defaults & Local Install Workflow
- Keep personal-use CLI guard defaults generous (`max_steps 150`, `max_weighted_budget 5000000`, `max_repeat_calls 4`) so multi-file refactors do not prematurely trigger `guard_stop`. These defaults now live in `harness/config.json` (the single source of truth, embedded into the binary); `-max-steps` / `-budget` / `-max-repeat` override them per run, and a present-but-broken harness file must fail closed rather than silently fall back.
- Local `$PATH` includes `~/.local/bin` (not `~/go/bin`). After modifying `pagent`, install binaries and verify:
  - `go vet ./... && go test -race -count=1 ./...`
  - `go build -o ./bin/pagent ./cmd/cli && go build -o ./bin/demo-mcp-server ./cmd/demo-mcp-server`
  - `install -m 755 ./bin/pagent ~/.local/bin/pagent && install -m 755 ./bin/demo-mcp-server ~/.local/bin/demo-mcp-server`
  - Keep `~/.config/pagent/.env` (`chmod 600`) synced for cross-directory execution.

## RSI design principle
- The model chooses how to solve each task and judges what it learned. Give it a usable execution environment, relevant context and general guidance. Enforce deterministic constraints such as authorization, budgets, evidence provenance and revision integrity.
- Keep domain procedures in scoped Skills and examples in Cases. Keep benchmark solvers and task-specific checks out of the default agent path. A matched quote, tool exit or repeated keyword alone does not establish task success or the value of a method.
