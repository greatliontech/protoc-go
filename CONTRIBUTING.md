# Contributing to `protoc-go`

Thank you for contributing to `github.com/greatliontech/protoc-go`.

## Prerequisites

- Go 1.27.2 or later (matching `go.mod`).
- Optional: `task` (Taskfile runner), `git`, and `cmake` if you plan to run the opt-in differential reference-compiler oracle suite (`-tags=protocgo_oracle`).

## Architecture and Contracts

- Review [docs/architecture.md](docs/architecture.md) for the four-tier acyclic package layout, virtual I/O boundaries, and registry-isolation invariants.
- Review [docs/specs/architecture.md](docs/specs/architecture.md) and the domain specifications under [docs/specs/](docs/specs/) before changing lexing, parsing, formatting, edition resolution, compilation, workspace queries, or plugin behavior.
- Public packages follow a 1:1 `<unit>.go` and `<unit>_test.go` pairing rule (with `doc.go`, `example_test.go`, `fuzz_test.go`, and `oracle_test.go` exempt), mechanically checked by `internal/arch`.

## Verification

Run the standard pure-Go checks before opening a pull request:

```sh
gofmt -l .
go mod tidy -diff
go build ./...
go vet ./...
GOOS=linux GOARCH=386 go vet ./...
GOOS=darwin go vet ./...
GOOS=windows go vet ./...
GOOS=freebsd go vet ./...
go test -race -count=1 ./...
```

Also verify the oracle build-tag files compile cleanly across platforms:

```sh
GOOS=linux go vet -tags=protocgo_oracle ./...
GOOS=darwin go vet -tags=protocgo_oracle ./...
GOOS=windows go vet -tags=protocgo_oracle ./...
GOOS=freebsd go vet -tags=protocgo_oracle ./...
```

When modifying lexers, parsers, formatters, wire decoders, path validators, or editor queries, run targeted fuzz smoke checks (Go requires `-fuzz` to match a single target per invocation):

```sh
go test -run='^$' -fuzz='^FuzzLexerLosslessAndLiteralDecoders$' -fuzztime=5s ./token
go test -run='^$' -fuzz='^FuzzParseLosslessAndAggregateRecovery$' -fuzztime=5s ./syntax
go test -run='^$' -fuzz='^FuzzFormatIdempotenceAndCommentConservation$' -fuzztime=5s ./format
go test -run='^$' -fuzz='^FuzzCompileAndExtractSummary$' -fuzztime=5s ./compile
go test -run='^$' -fuzz='^FuzzUnmarshalAndApplyPluginWire$' -fuzztime=5s ./plugin
go test -run='^$' -fuzz='^FuzzWorkspaceEditorQueries$' -fuzztime=5s ./workspace
```

If you have `stipulator` installed, verify specification compilation and binding resolution:

```sh
stipulator compile
stipulator verify --no-test
```

## Commits and Releases

This repository uses [Conventional Commits](https://www.conventionalcommits.org/) with automated semantic releases (`fix:` and `perf:` for patches, `feat:` for minor versions, `docs:`, `test:`, and `chore:` for non-releasing changes). Release tags are minted automatically by CI after checks pass on `main`.
