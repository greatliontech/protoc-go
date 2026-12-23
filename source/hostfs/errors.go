package hostfs

import "fmt"

type sentinelError string

func (e sentinelError) Error() string { return string(e) }

const (
	// ErrInvalidConfig indicates an invalid hostfs Mapping or empty disk path.
	ErrInvalidConfig sentinelError = "hostfs: invalid configuration"

	// ErrUnmapped indicates that a host disk path does not fall under any
	// configured include root or prefix mapping.
	ErrUnmapped sentinelError = "hostfs: disk path outside configured mappings"

	// ErrShadowed indicates that a host disk path maps to a virtual path that is
	// shadowed by an existing file in an earlier higher-precedence mapping.
	ErrShadowed sentinelError = "hostfs: disk path shadowed by earlier mapping"

	// ErrExternalSymlink indicates that a symbolic link resolved outside its
	// confined include root, was rejected when AllowExternalSymlinks is false,
	// or changed concurrently during a confined file open.
	ErrExternalSymlink sentinelError = "hostfs: external symlink rejected"

	// ErrSymlinkLimit indicates that directory discovery exceeded the
	// per-mapping symbolic-link visit budget or nested depth limit.
	ErrSymlinkLimit sentinelError = "hostfs: symlink traversal limit exceeded"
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
