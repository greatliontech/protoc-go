// Package hostfs provides an isolated outer host-filesystem source.Resolver
// adapter supporting ordered `-I` include directories, `<virtual>=<disk>`
// prefix mappings, symlink-confined root opens, and bidirectional virtual/disk
// path resolution with shadowing detection.
package hostfs

import (
	"errors"
	"fmt"
)

var (
	// ErrInvalidConfig indicates an invalid hostfs Mapping or empty disk path.
	ErrInvalidConfig = errors.New("hostfs: invalid configuration")

	// ErrUnmapped indicates that a host disk path does not fall under any
	// configured include root or prefix mapping.
	ErrUnmapped = errors.New("hostfs: disk path outside configured mappings")

	// ErrShadowed indicates that a host disk path maps to a virtual path that is
	// shadowed by an existing file in an earlier higher-precedence mapping.
	ErrShadowed = errors.New("hostfs: disk path shadowed by earlier mapping")
)

// ShadowedError reports that DiskPath maps to VirtualPath under a configured
// mapping, but an earlier higher-precedence mapping resolves VirtualPath to
// ShadowingDiskPath instead.
type ShadowedError struct {
	DiskPath          string
	VirtualPath       string
	ShadowingDiskPath string
}

// Error formats the shadowing diagnostic.
func (e *ShadowedError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf(
		"hostfs: disk file %q (virtual %q) is shadowed by %q",
		e.DiskPath,
		e.VirtualPath,
		e.ShadowingDiskPath,
	)
}

// Unwrap returns ErrShadowed so errors.Is(err, ErrShadowed) succeeds.
func (e *ShadowedError) Unwrap() error {
	return ErrShadowed
}
