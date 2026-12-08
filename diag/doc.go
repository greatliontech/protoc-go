// Package diag provides immutable structured lexical, syntax, and semantic
// diagnostics, secondary labeled spans, deterministic ordering, and 1-based
// Tab-8 human formatting with zero Protocol Buffers runtime dependencies.
//
// [Bag] accumulates diagnostics during lexing, parsing, and semantic analysis
// and emits deterministically sorted snapshots via [Bag.Sorted].
package diag
