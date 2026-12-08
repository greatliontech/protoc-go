package source

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
)

// Resolver opens canonical forward-slash virtual import paths as raw bytes.
//
// Implementations must validate paths with ValidatePath (returning an error
// wrapping ErrInvalidPath on invalid paths) and return an error wrapping
// ErrNotFound when a valid path does not exist as a regular file.
type Resolver interface {
	Open(path string) ([]byte, error)
}

// ResolverFunc adapts a function into a Resolver, enforcing canonical path
// validation prior to invoking fn.
type ResolverFunc func(path string) ([]byte, error)

// Open validates path and invokes fn.
func (fn ResolverFunc) Open(path string) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if fn == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	return fn(path)
}

// MapResolver serves an immutable in-memory map of canonical virtual paths to
// file contents.
type MapResolver struct {
	files map[string][]byte
	paths []string
}

// NewMap constructs an immutable MapResolver from files, validating every path
// and defensively cloning every byte slice.
func NewMap(files map[string][]byte) (*MapResolver, error) {
	if len(files) == 0 {
		return &MapResolver{}, nil
	}
	copied := make(map[string][]byte, len(files))
	paths := make([]string, 0, len(files))
	for p, data := range files {
		if err := ValidatePath(p); err != nil {
			return nil, err
		}
		copied[p] = bytes.Clone(data)
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return &MapResolver{
		files: copied,
		paths: paths,
	}, nil
}

// MustNewMap is like NewMap but panics if any key fails ValidatePath.
func MustNewMap(files map[string][]byte) *MapResolver {
	r, err := NewMap(files)
	if err != nil {
		panic(err)
	}
	return r
}

// Open returns a defensive copy of the file bytes at path.
func (m *MapResolver) Open(path string) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	data, ok := m.files[path]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	return bytes.Clone(data), nil
}

// Exists reports whether path is a valid canonical virtual path stored in m
// without cloning its bytes or allocating an ErrNotFound wrapper.
func (m *MapResolver) Exists(path string) (bool, error) {
	if err := ValidatePath(path); err != nil {
		return false, err
	}
	if m == nil {
		return false, nil
	}
	_, ok := m.files[path]
	return ok, nil
}

// Paths returns the sorted list of canonical virtual paths stored in m.
func (m *MapResolver) Paths() []string {
	if m == nil || len(m.paths) == 0 {
		return nil
	}
	return slices.Clone(m.paths)
}

// FSResolver adapts an io/fs.FS into a Resolver.
type FSResolver struct {
	fsys fs.FS
}

// NewFS wraps fsys as a Resolver.
func NewFS(fsys fs.FS) *FSResolver {
	return &FSResolver{fsys: fsys}
}

// Open validates path and reads the regular file from the underlying fs.FS.
// Directories and missing entries return an error wrapping ErrNotFound.
func (r *FSResolver) Open(path string) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if r == nil || r.fsys == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	if statFS, ok := r.fsys.(fs.StatFS); ok {
		preInfo, preErr := statFS.Stat(path)
		if preErr != nil {
			if errors.Is(preErr, fs.ErrNotExist) {
				return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
			}
			return nil, fmt.Errorf("source: stat %q: %w", path, preErr)
		}
		if !preInfo.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %s is not a regular file", ErrNotFound, path)
		}
	}
	f, err := r.fsys.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
		}
		return nil, fmt.Errorf("source: open %q: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
		}
		return nil, fmt.Errorf("source: stat %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrNotFound, path)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("source: read %q: %w", path, err)
	}
	return data, nil
}

// Chain composes multiple Resolvers in strict precedence order.
type Chain struct {
	resolvers []Resolver
}

// NewChain returns a Resolver that queries each non-nil resolver in order,
// advancing to the next resolver only when Open returns ErrNotFound.
func NewChain(resolvers ...Resolver) *Chain {
	filtered := make([]Resolver, 0, len(resolvers))
	for _, r := range resolvers {
		if r != nil {
			filtered = append(filtered, r)
		}
	}
	return &Chain{resolvers: filtered}
}

// Open queries each underlying resolver in order until a file is found or a
// non-ErrNotFound error occurs.
func (c *Chain) Open(path string) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if c == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	for _, r := range c.resolvers {
		data, err := r.Open(path)
		if err == nil {
			return data, nil
		}
		if errors.Is(err, ErrNotFound) {
			continue
		}
		return nil, err
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
}
