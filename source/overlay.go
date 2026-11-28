package source

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
)

type overlayEntry struct {
	content []byte
	deleted bool
}

// Overlay is an immutable copy-on-write Resolver layered over a base Resolver,
// supporting in-memory file additions, modifications, and deletion tombstones.
type Overlay struct {
	base      Resolver
	overrides map[string]overlayEntry
}

// NewOverlay constructs an empty immutable Overlay backed by base (which may be nil).
func NewOverlay(base Resolver) *Overlay {
	return &Overlay{base: base}
}

// WithFile returns a new Overlay where path resolves to a defensive copy of content.
func (o *Overlay) WithFile(path string, content []byte) (*Overlay, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	next := o.clone()
	next.overrides[path] = overlayEntry{
		content: bytes.Clone(content),
	}
	return next, nil
}

// WithDeleted returns a new Overlay where path is masked by a deletion
// tombstone so Open(path) returns ErrNotFound without querying the base Resolver.
func (o *Overlay) WithDeleted(path string) (*Overlay, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	next := o.clone()
	next.overrides[path] = overlayEntry{
		deleted: true,
	}
	return next, nil
}

// WithoutOverride returns a new Overlay with any override or deletion tombstone
// for path removed, restoring fallback to the base Resolver.
func (o *Overlay) WithoutOverride(path string) (*Overlay, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if o == nil || len(o.overrides) == 0 {
		return o.clone(), nil
	}
	if _, ok := o.overrides[path]; !ok {
		return o, nil
	}
	next := &Overlay{
		base:      o.base,
		overrides: make(map[string]overlayEntry, len(o.overrides)-1),
	}
	for k, v := range o.overrides {
		if k != path {
			next.overrides[k] = v
		}
	}
	return next, nil
}

// Open resolves path from the overlay first (returning ErrNotFound on deletion
// tombstones) and falls back to the base Resolver when path is not overridden.
func (o *Overlay) Open(path string) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if o == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	if entry, ok := o.overrides[path]; ok {
		if entry.deleted {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
		}
		return bytes.Clone(entry.content), nil
	}
	if o.base == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	return o.base.Open(path)
}

// HasOverride reports whether path is overridden in o and whether that override
// is a deletion tombstone.
func (o *Overlay) HasOverride(path string) (overridden bool, deleted bool) {
	if o == nil || len(o.overrides) == 0 {
		return false, false
	}
	entry, ok := o.overrides[path]
	if !ok {
		return false, false
	}
	return true, entry.deleted
}

// OverriddenPaths returns the sorted list of paths currently overridden (added,
// modified, or deleted) in o.
func (o *Overlay) OverriddenPaths() []string {
	if o == nil || len(o.overrides) == 0 {
		return nil
	}
	paths := make([]string, 0, len(o.overrides))
	for k := range o.overrides {
		paths = append(paths, k)
	}
	slices.Sort(paths)
	return paths
}

func (o *Overlay) clone() *Overlay {
	if o == nil {
		return &Overlay{overrides: make(map[string]overlayEntry, 1)}
	}
	var cloned map[string]overlayEntry
	if len(o.overrides) == 0 {
		cloned = make(map[string]overlayEntry, 1)
	} else {
		cloned = maps.Clone(o.overrides)
	}
	return &Overlay{
		base:      o.base,
		overrides: cloned,
	}
}
