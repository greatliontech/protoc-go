// Package workspace provides concurrency-safe immutable workspace snapshots,
// content-addressed CST and FileSummary incremental compilation firewalls, and
// protocol-free language-intelligence queries over byte offsets and spans.
//
// Construct a workspace with [New], fork immutable [Snapshot] values with
// [Snapshot.Update] and [Snapshot.Delete], and run protocol-agnostic queries
// such as [Snapshot.Locate], [Snapshot.Definition], [Snapshot.References],
// [Snapshot.Hover], [Snapshot.Completions], [Snapshot.DocumentSymbols],
// [Snapshot.WorkspaceSymbols], [Snapshot.SemanticTokens],
// [Snapshot.FoldingRanges], [Snapshot.SelectionRanges], and [Snapshot.Rename].
package workspace
