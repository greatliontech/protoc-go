# Contributing to `protoc-go`

Thank you for contributing to `github.com/greatliontech/protoc-go`.

## Prerequisites

- Go 1.27.2 or later (matching `go.mod`).
- Optional: `task` (Taskfile runner), `git`, `cmake`, and a C++ toolchain if you plan to build and run the opt-in differential reference-compiler oracle suite (`task test:oracle` / `-tags=protocgo_oracle`).
- Optional: `stipulator` if you plan to verify specification bindings locally.

## Architecture and Contracts

- Review [docs/architecture.md](docs/architecture.md) for the four-tier acyclic package layout, virtual I/O boundaries, and registry-isolation invariants.
- Review [docs/specs/architecture.md](docs/specs/architecture.md) and the domain specifications indexed in [docs/architecture.md](docs/architecture.md#domain-specifications) before changing lexing, parsing, formatting, edition resolution, compilation, workspace queries, or plugin behavior.
- Public packages follow a 1:1 `<unit>.go` and `<unit>_test.go` pairing rule (with `doc.go`, `example_test.go`, `fuzz_test.go`, and `oracle_test.go` exempt), mechanically checked by `internal/arch`.

## Verification

Run the pure-Go checks before opening a pull request:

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

When modifying packages that define `fuzz_test.go` targets, run targeted fuzz smoke checks on the touched packages (Go requires `-fuzz` to match a single target per invocation):

```sh
go test -run='^$' -fuzz='^FuzzLineIndexRoundTrip$' -fuzztime=5s ./span
go test -run='^$' -fuzz='^FuzzLexerLosslessAndLiteralDecoders$' -fuzztime=5s ./token
go test -run='^$' -fuzz='^FuzzCSTBuilderRedNavigationAndComments$' -fuzztime=5s ./cst
go test -run='^$' -fuzz='^FuzzParseLosslessAndAggregateRecovery$' -fuzztime=5s ./syntax
go test -run='^$' -fuzz='^FuzzFormatIdempotenceAndCommentConservation$' -fuzztime=5s ./format
go test -run='^$' -fuzz='^FuzzValidatePathAndOverlay$' -fuzztime=5s ./source
go test -run='^$' -fuzz='^FuzzHostFSParseFlagAndPathConfinement$' -fuzztime=5s ./source/hostfs
go test -run='^$' -fuzz='^FuzzEditionHeadersAndFeatureSetWire$' -fuzztime=5s ./edition
go test -run='^$' -fuzz='^FuzzBuildFileDescriptorSetAndRetentionWire$' -fuzztime=5s ./descriptor
go test -run='^$' -fuzz='^FuzzCompileAndExtractSummary$' -fuzztime=5s ./compile
go test -run='^$' -fuzz='^FuzzUnmarshalAndApplyPluginWire$' -fuzztime=5s ./plugin
go test -run='^$' -fuzz='^FuzzWorkspaceEditorQueries$' -fuzztime=5s ./workspace
```

If you have `stipulator` installed, verify specification compilation and binding resolution:

```sh
stipulator compile
stipulator verify --no-test
```

If you have `task`, `git`, `cmake`, and a C++ toolchain installed, you can provision and run the differential reference-compiler oracle suite via `task test:oracle`, or run the full repository gate (including `stipulator`) in one command when `stipulator` is also installed:

```sh
task check
```

## Commits and Releases

This repository uses [Conventional Commits](https://www.conventionalcommits.org/) with automated semantic releases (`fix:` and `perf:` for patches, `feat:` for minor versions, `docs:`, `test:`, and `chore:` for non-releasing changes). Release tags are minted automatically by CI after checks pass on `main`.
