# Madeleine

Design authority: `docs/design.md`.

## Rules

- `internal/store` must never import `internal/madeleine`.
- Run external binaries (`git`, `gh`, `agy`) only through argument-array `exec.CommandContext`, never shell strings.
- Always `defer rows.Close()` and check `rows.Err()` on SQL queries.
- All harness integrations must fail open and never block tool calls or session exit on LLM calls.

## Validation

- Go: `make check` (`golangci-lint`, `go test -race`, `go vet`, `go build`)
- Pi: `npm --prefix harnesses/pi run check`
