# Madeleine

Design authority: `docs/design.md`.
Exported Go interface contract snapshot: `docs/interfaces.txt` (enforced by `test/arch/boundaries_test.go`).

## Rules

- Preserve the module DAG enforced by `.golangci.yml` (`depguard`) and `test/arch/boundaries_test.go`:
  - `internal/store` is a leaf package and the sole owner of `modernc.org/sqlite`.
  - `os/exec` is restricted to `internal/gitcmd` and `internal/harness/agy`.
  - `internal/format` canonically owns all `<madeleine-*>` XML rendering and summary prompt/response parsing.
  - `harnesses/pi` stays a thin Protocol v5 adapter (no XML rendering, prompt assembly, or `git log` history inspection).
- Run external binaries (`git`, `gh`, `agy`) only through argument-array `exec.CommandContext`, never shell strings.
- Always `defer rows.Close()` and check `rows.Err()` on SQL queries.
- All harness integrations must fail open and never block tool calls or session exit on LLM calls.
- When intentionally changing any exported `internal/*` API, regenerate `docs/interfaces.txt` via `UPDATE_INTERFACES=1 go test ./test/arch` and review the diff.

## Validation

- Go: `make check` (`fmt-check`, `golangci-lint`, `go test -race` incl. `./test/arch` and `./test/e2e`, `go vet`, `go build`)
- Pi: `npm --prefix harnesses/pi run check`
