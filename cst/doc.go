// Package cst provides an immutable, position-independent lossless concrete
// syntax tree (Green nodes and tokens with structural sharing), on-demand
// parent and byte-offset navigation cursors (Red nodes and tokens), and
// canonical SourceCodeInfo documentation comment stripping and attachment.
//
// Construct Green trees with [Builder], wrap them in Red cursors via [NewRoot],
// and extract attached or detached documentation comments with [HarvestBetween]
// and [CommentTracker].
package cst
