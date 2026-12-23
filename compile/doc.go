// Package compile implements semantic Protocol Buffers compilation across
// Proto2, Proto3, and Editions 2023 through 2026.
//
// Compilation covers trivia-insensitive [FileSummary] extraction, composable
// shallow ([WalkMessageMembers], [WalkEnumMembers], [WalkServiceMembers],
// [WalkExtendMembers]) and scoped recursive ([WalkFile]) CST traversal,
// closure-only virtual import resolution (including public, weak, and
// option_dependency imports), C++ non-backtracking lexical scoping, group, map,
// and json_name lowering, two-stage option and textformat/Any evaluation,
// edition validation, SourceCodeInfo synthesis, and isolated protoreflect
// descriptor materialization. Enable Options.Partial for resilient partial
// compilation of incomplete in-editor buffers.
package compile
