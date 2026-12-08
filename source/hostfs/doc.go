// Package hostfs provides an isolated outer host-filesystem [source.Resolver]
// adapter supporting ordered -I include directories, <virtual>=<disk> prefix
// mappings, symlink-confined root opens via os.Root, and bidirectional virtual
// and disk path resolution with shadowing detection.
//
// Core compiler and workspace packages never import hostfs, preserving pure
// virtual I/O boundaries across lower tiers.
package hostfs
