// Package wkt embeds the single canonical 20-file google/protobuf/*.proto
// well-known-type standard include bundle and exposes both a virtual
// source.Resolver and pre-materialized descriptor graphs.
package wkt

import (
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"sync"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

//go:embed google/protobuf/*.proto google/protobuf/compiler/*.proto
var protoFS embed.FS

//go:embed wkt.binpb
var rawDescriptorSet []byte

var (
	getResolver = sync.OnceValue(func() source.Resolver {
		paths, _ := getPathsAndSet()
		files := make(map[string][]byte, len(paths))
		for _, p := range paths {
			data, err := fs.ReadFile(protoFS, p)
			if err != nil {
				panic(fmt.Sprintf("wkt: reading embedded %s: %v", p, err))
			}
			files[p] = data
		}
		return source.MustNewMap(files)
	})

	getPathsAndSet = sync.OnceValues(func() ([]string, map[string]struct{}) {
		var paths []string
		err := fs.WalkDir(protoFS, "google/protobuf", func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() {
				paths = append(paths, p)
			}
			return nil
		})
		if err != nil {
			panic(fmt.Sprintf("wkt: walking embedded .proto bundle: %v", err))
		}
		slices.Sort(paths)
		set := make(map[string]struct{}, len(paths))
		for _, p := range paths {
			set[p] = struct{}{}
		}
		return paths, set
	})

	getDescriptorSet = sync.OnceValue(func() *descriptor.Set {
		fds := &descriptorpb.FileDescriptorSet{}
		unmarshalOpts := proto.UnmarshalOptions{
			Resolver: new(protoregistry.Types),
		}
		if err := unmarshalOpts.Unmarshal(rawDescriptorSet, fds); err != nil {
			panic(fmt.Sprintf("wkt: unmarshaling embedded wkt.binpb: %v", err))
		}
		set, err := descriptor.BuildFileDescriptorSet(fds, descriptor.DefaultBuildOptions())
		if err != nil {
			panic(fmt.Sprintf("wkt: materializing embedded descriptor set: %v", err))
		}
		return set
	})
)

// Paths returns the sorted list of all 20 canonical google/protobuf/*.proto
// virtual import paths in the standard bundle.
func Paths() []string {
	paths, _ := getPathsAndSet()
	return slices.Clone(paths)
}

// Contains reports whether path names one of the 20 canonical google/protobuf/*.proto
// files in the standard bundle.
func Contains(path string) bool {
	_, set := getPathsAndSet()
	_, ok := set[path]
	return ok
}

// Resolver returns a virtual source.Resolver serving the 20 embedded canonical
// google/protobuf/*.proto source files.
func Resolver() source.Resolver {
	return getResolver()
}

// DescriptorSet returns the immutable pre-materialized *descriptor.Set for all
// 20 canonical google/protobuf/*.proto files.
func DescriptorSet() *descriptor.Set {
	return getDescriptorSet()
}

// Files returns the isolated *protoregistry.Files containing all 20 canonical
// google/protobuf/*.proto FileDescriptors.
func Files() *protoregistry.Files {
	return getDescriptorSet().ProtoRegistry()
}

// Types returns the isolated *descriptor.Types registry containing all message,
// enum, and extension types across the 20 canonical google/protobuf/*.proto files.
func Types() *descriptor.Types {
	return getDescriptorSet().Types()
}

// Lookup looks up a pre-materialized canonical WKT *descriptor.File by path.
func Lookup(path string) (*descriptor.File, bool) {
	return getDescriptorSet().FileByPath(path)
}

// LookupReflect looks up a pre-materialized canonical WKT protoreflect.FileDescriptor by path.
func LookupReflect(path string) (protoreflect.FileDescriptor, bool) {
	f, ok := getDescriptorSet().FileByPath(path)
	if !ok {
		return nil, false
	}
	return f, true
}

// FallbackResolver returns a descriptor.FallbackResolver backed by the 20
// pre-materialized canonical WKT FileDescriptors.
func FallbackResolver() descriptor.FallbackResolver {
	return getDescriptorSet()
}
