// Package format rewrites valid Protocol Buffers source files across Proto2,
// Proto3, Edition 2023, Edition 2024, and Edition 2026 into a single
// zero-configuration canonical form directly from the lossless concrete syntax
// tree, preserving compiled descriptor semantics and 100% of comments.
//
// [Format] rejects inputs containing syntax errors with a [*ParseError]
// wrapping [ErrParse] and is idempotent on all valid inputs.
package format
