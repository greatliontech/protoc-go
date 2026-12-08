// Package source defines pure virtual forward-slash source resolution seams and
// in-memory, io/fs, chain, and copy-on-write overlay adapters for Protocol
// Buffers compilation and incremental workspaces.
//
// All virtual paths are validated against canonical forward-slash rules via
// [ValidatePath], isolating core compiler packages from host filesystem I/O.
package source
