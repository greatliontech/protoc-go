// Package syntax provides an error-recovering Protocol Buffers (.proto) and
// textformat option-aggregate parser producing lossless concrete syntax trees
// and zero-copy typed declaration views across Proto2, Proto3, Edition 2023,
// Edition 2024, and Edition 2026.
//
// [Parse] never aborts on the first syntax error: it recovers partial
// declarations and attaches structured span-accurate diagnostics so formatters,
// linters, and editor workspaces operate seamlessly on incomplete buffers.
package syntax
