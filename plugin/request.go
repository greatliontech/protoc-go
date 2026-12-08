package plugin

import (
	"fmt"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

// RequestOptions configures host-side projection of a compiled closure or
// materialized descriptor.Set into a CodeGeneratorRequest. Use
// DefaultRequestOptions() for standard defaults (`IncludeSourceInfo: true`).
type RequestOptions struct {
	// FilesToGenerate lists the target .proto virtual paths in caller order.
	// When empty on BuildRequest, it defaults to res.Entries() in caller order.
	FilesToGenerate []string

	// Parameter is the optional generator parameter string (`--<name>_opt`).
	Parameter string

	// CompilerVersion is the optional compiler version banner attached to the request.
	CompilerVersion *pluginpb.Version

	// IncludeSourceInfo controls whether SourceCodeInfo is retained on emitted
	// FileDescriptorProtos.
	IncludeSourceInfo bool
}

// DefaultRequestOptions returns standard RequestOptions (`IncludeSourceInfo: true`).
func DefaultRequestOptions() RequestOptions {
	return RequestOptions{
		IncludeSourceInfo: true,
	}
}

// BuildRequest projects a clean compiled *compile.Result into a canonical
// CodeGeneratorRequest with post-order topological traversal across both
// `dependency` and `option_dependency`, placing full source-retention
// FileDescriptorProtos for target files into `source_file_descriptors` and
// stripping `RETENTION_SOURCE` options strictly on target files inside `proto_file`.
func BuildRequest(res *compile.Result, opts RequestOptions) (*pluginpb.CodeGeneratorRequest, error) {
	if res == nil {
		return nil, &Error{
			Reason: "nil compile.Result",
			Err:    ErrInvalidRequest,
		}
	}
	if res.HasErrors() || res.Set() == nil {
		return nil, &Error{
			Reason: "cannot project CodeGeneratorRequest from compile.Result with compilation errors",
			Err:    ErrInvalidRequest,
		}
	}
	rawTargets := opts.FilesToGenerate
	if len(rawTargets) == 0 {
		rawTargets = res.Entries()
	}
	if len(rawTargets) == 0 {
		return nil, &Error{
			Reason: "FilesToGenerate must not be empty",
			Err:    ErrInvalidRequest,
		}
	}
	targets := make([]string, 0, len(rawTargets))
	targetSet := make(map[string]bool, len(rawTargets))
	for _, t := range rawTargets {
		if err := source.ValidatePath(t); err != nil {
			return nil, &Error{
				File:   t,
				Reason: err.Error(),
				Err:    ErrInvalidRequest,
			}
		}
		if _, ok := res.FileByPath(t); !ok {
			return nil, &Error{
				File:   t,
				Reason: "target file not present in compile.Result",
				Err:    ErrInvalidRequest,
			}
		}
		if targetSet[t] {
			continue
		}
		targetSet[t] = true
		targets = append(targets, t)
	}

	req := &pluginpb.CodeGeneratorRequest{
		FileToGenerate: targets,
	}
	if opts.Parameter != "" {
		req.Parameter = proto.String(opts.Parameter)
	}
	if opts.CompilerVersion != nil {
		req.CompilerVersion = proto.Clone(opts.CompilerVersion).(*pluginpb.Version)
	}

	seen := make(map[string]bool, len(res.Files())+4)
	var visit func(path string)
	visit = func(path string) {
		if path == "" || seen[path] {
			return
		}
		cf, ok := res.FileByPath(path)
		if !ok || cf == nil {
			return
		}
		seen[path] = true
		srcProto := cf.SourceProto()
		if srcProto == nil {
			return
		}
		descriptor.HydrateOptions(srcProto, res.Set().Types())
		for _, dep := range srcProto.GetDependency() {
			visit(dep)
		}
		for _, odep := range srcProto.GetOptionDependency() {
			visit(odep)
		}
		if !opts.IncludeSourceInfo {
			srcProto.SourceCodeInfo = nil
		}
		if targetSet[path] {
			rtProto := cf.RuntimeProto()
			if rtProto == nil {
				return
			}
			if !opts.IncludeSourceInfo {
				rtProto.SourceCodeInfo = nil
			}
			req.SourceFileDescriptors = append(req.SourceFileDescriptors, srcProto)
			req.ProtoFile = append(req.ProtoFile, rtProto)
		} else {
			req.ProtoFile = append(req.ProtoFile, srcProto)
		}
	}

	for _, t := range targets {
		visit(t)
	}
	return req, nil
}

// BuildRequestFromSet projects an arbitrary *descriptor.Set (such as one loaded
// from a .binpb FileDescriptorSet or workspace.CompileResult) into a canonical
// CodeGeneratorRequest.
func BuildRequestFromSet(set *descriptor.Set, opts RequestOptions) (*pluginpb.CodeGeneratorRequest, error) {
	if set == nil {
		return nil, &Error{
			Reason: "nil descriptor.Set",
			Err:    ErrInvalidRequest,
		}
	}
	if len(opts.FilesToGenerate) == 0 {
		return nil, &Error{
			Reason: "FilesToGenerate must not be empty",
			Err:    ErrInvalidRequest,
		}
	}

	targets := make([]string, 0, len(opts.FilesToGenerate))
	targetSet := make(map[string]bool, len(opts.FilesToGenerate))
	for _, t := range opts.FilesToGenerate {
		if err := source.ValidatePath(t); err != nil {
			return nil, &Error{
				File:   t,
				Reason: err.Error(),
				Err:    ErrInvalidRequest,
			}
		}
		if _, err := set.FindFileByPath(t); err != nil {
			return nil, &Error{
				File:   t,
				Reason: "target file not present in descriptor.Set",
				Err:    ErrInvalidRequest,
			}
		}
		if targetSet[t] {
			continue
		}
		targetSet[t] = true
		targets = append(targets, t)
	}

	req := &pluginpb.CodeGeneratorRequest{
		FileToGenerate: targets,
	}
	if opts.Parameter != "" {
		req.Parameter = proto.String(opts.Parameter)
	}
	if opts.CompilerVersion != nil {
		req.CompilerVersion = proto.Clone(opts.CompilerVersion).(*pluginpb.Version)
	}

	seen := make(map[string]bool, len(set.Files())+4)
	var visit func(fd protoreflect.FileDescriptor) error
	visit = func(fd protoreflect.FileDescriptor) error {
		if fd == nil || fd.IsPlaceholder() || seen[fd.Path()] {
			return nil
		}
		seen[fd.Path()] = true
		for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
			if err := visit(imps.Get(i).FileDescriptor); err != nil {
				return err
			}
		}
		for i, oimps := 0, descriptor.OptionImports(fd); i < oimps.Len(); i++ {
			odep := oimps.Get(i).FileDescriptor
			if odep != nil && odep.IsPlaceholder() {
				if resolved, err := set.FindFileByPath(odep.Path()); err == nil {
					odep = resolved
				}
			}
			if err := visit(odep); err != nil {
				return err
			}
		}

		srcProto := descriptor.ToFileDescriptorProto(fd)
		if !opts.IncludeSourceInfo {
			srcProto.SourceCodeInfo = nil
		}
		if targetSet[fd.Path()] {
			req.SourceFileDescriptors = append(req.SourceFileDescriptors, srcProto)
			rtProto := descriptor.StripSourceRetention(srcProto, set.Types())
			req.ProtoFile = append(req.ProtoFile, rtProto)
		} else {
			req.ProtoFile = append(req.ProtoFile, srcProto)
		}
		return nil
	}

	for _, t := range targets {
		fd, err := set.FindFileByPath(t)
		if err != nil {
			return nil, &Error{
				File:   t,
				Reason: err.Error(),
				Err:    ErrInvalidRequest,
			}
		}
		if err := visit(fd); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// Parameter holds a single parsed generator option entry (`Key=Value` or bare `Key` flag).
type Parameter struct {
	Key      string
	Value    string
	HasValue bool
}

// Parameters provides an immutable parsed view over a comma-separated
// CodeGeneratorRequest.parameter string.
type Parameters struct {
	raw     string
	entries []Parameter
}

// ParseParameters parses a comma-delimited generator parameter string into
// ordered key/value and bare-flag entries (ignoring empty comma segments).
func ParseParameters(raw string) Parameters {
	if raw == "" {
		return Parameters{}
	}
	var entries []Parameter
	for seg := range strings.SplitSeq(raw, ",") {
		if seg == "" {
			continue
		}
		if eq := strings.IndexByte(seg, '='); eq >= 0 {
			entries = append(entries, Parameter{
				Key:      seg[:eq],
				Value:    seg[eq+1:],
				HasValue: true,
			})
		} else {
			entries = append(entries, Parameter{
				Key: seg,
			})
		}
	}
	return Parameters{raw: raw, entries: entries}
}

// Raw returns the original unsplit parameter string.
func (p Parameters) Raw() string { return p.raw }

// All returns a defensive copy of all parsed Parameter entries in appearance order.
func (p Parameters) All() []Parameter { return slices.Clone(p.entries) }

// Has reports whether key was specified at least once.
func (p Parameters) Has(key string) bool {
	for _, e := range p.entries {
		if e.Key == key {
			return true
		}
	}
	return false
}

// Get returns the last value assigned to key (and true), or ("", false) if absent.
func (p Parameters) Get(key string) (string, bool) {
	for i := len(p.entries) - 1; i >= 0; i-- {
		if p.entries[i].Key == key {
			return p.entries[i].Value, true
		}
	}
	return "", false
}

// Values returns all values assigned to key in appearance order.
func (p Parameters) Values(key string) []string {
	var out []string
	for _, e := range p.entries {
		if e.Key == key {
			out = append(out, e.Value)
		}
	}
	return out
}

// Comments holds raw SourceCodeInfo comment blocks attached to a descriptor.
type Comments struct {
	LeadingDetached []string
	Leading         string
	Trailing        string
}

// HydrateOptions configures plugin-side hydration of a CodeGeneratorRequest. Use
// DefaultHydrateOptions() for standard defaults (`Fallback: wkt.FallbackResolver()`).
type HydrateOptions struct {
	AllowUnstable   bool
	FeatureDefaults *descriptorpb.FeatureSetDefaults
	Fallback        descriptor.FallbackResolver
}

// DefaultHydrateOptions returns standard HydrateOptions (`Fallback: wkt.FallbackResolver()`).
func DefaultHydrateOptions() HydrateOptions {
	return HydrateOptions{
		Fallback: wkt.FallbackResolver(),
	}
}

// Request is an immutable, hydrated plugin-side view over a CodeGeneratorRequest
// with isolated runtime-retention and source-retention descriptor graphs.
type Request struct {
	raw           *pluginpb.CodeGeneratorRequest
	params        Parameters
	runtimeSet    *descriptor.Set
	sourceSet     *descriptor.Set
	filesToGenSrc []*descriptor.File
	filesToGenRt  []*descriptor.File
}

// NewRequest validates and hydrates raw into isolated runtime-retention and
// source-retention *descriptor.Set graphs (automatically resolving custom
// options and custom FeatureSet extensions declared in the request closure
// without touching global registries).
func NewRequest(raw *pluginpb.CodeGeneratorRequest, opts HydrateOptions) (*Request, error) {
	if raw == nil {
		return nil, &Error{
			Reason: "nil CodeGeneratorRequest",
			Err:    ErrInvalidRequest,
		}
	}
	if len(raw.GetFileToGenerate()) == 0 {
		return nil, &Error{
			Reason: "CodeGeneratorRequest.file_to_generate is empty",
			Err:    ErrInvalidRequest,
		}
	}

	protoByName := make(map[string]*descriptorpb.FileDescriptorProto, len(raw.GetProtoFile()))
	for _, fdp := range raw.GetProtoFile() {
		name := fdp.GetName()
		if err := source.ValidatePath(name); err != nil {
			return nil, &Error{
				File:   name,
				Reason: fmt.Sprintf("invalid proto_file name: %v", err),
				Err:    ErrInvalidRequest,
			}
		}
		if _, dup := protoByName[name]; dup {
			return nil, &Error{
				File:   name,
				Reason: "duplicate entry in CodeGeneratorRequest.proto_file",
				Err:    ErrInvalidRequest,
			}
		}
		protoByName[name] = fdp
	}

	sourceOverrideByName := make(map[string]*descriptorpb.FileDescriptorProto, len(raw.GetSourceFileDescriptors()))
	for _, sfdp := range raw.GetSourceFileDescriptors() {
		name := sfdp.GetName()
		if err := source.ValidatePath(name); err != nil {
			return nil, &Error{
				File:   name,
				Reason: fmt.Sprintf("invalid source_file_descriptors name: %v", err),
				Err:    ErrInvalidRequest,
			}
		}
		if _, exists := protoByName[name]; !exists {
			return nil, &Error{
				File:   name,
				Reason: "source_file_descriptors entry has no matching proto_file entry",
				Err:    ErrInvalidRequest,
			}
		}
		if _, dup := sourceOverrideByName[name]; dup {
			return nil, &Error{
				File:   name,
				Reason: "duplicate entry in CodeGeneratorRequest.source_file_descriptors",
				Err:    ErrInvalidRequest,
			}
		}
		sourceOverrideByName[name] = sfdp
	}

	uniqueTargets := make([]string, 0, len(raw.GetFileToGenerate()))
	seenTargets := make(map[string]bool, len(raw.GetFileToGenerate()))
	for _, target := range raw.GetFileToGenerate() {
		if err := source.ValidatePath(target); err != nil {
			return nil, &Error{
				File:   target,
				Reason: fmt.Sprintf("invalid file_to_generate path: %v", err),
				Err:    ErrInvalidRequest,
			}
		}
		if _, ok := protoByName[target]; !ok {
			return nil, &Error{
				File:   target,
				Reason: "file_to_generate entry missing from proto_file",
				Err:    ErrInvalidRequest,
			}
		}
		if seenTargets[target] {
			continue
		}
		seenTargets[target] = true
		uniqueTargets = append(uniqueTargets, target)
	}

	baseBuildOpts := descriptor.BuildOptions{
		Fallback:        opts.Fallback,
		FeatureDefaults: opts.FeatureDefaults,
		AllowUnstable:   opts.AllowUnstable,
	}

	runtimeSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: raw.GetProtoFile(),
	}, baseBuildOpts)
	if err != nil {
		return nil, &Error{
			Reason: err.Error(),
			Err:    ErrInvalidRequest,
		}
	}

	sourceSet := runtimeSet
	if len(sourceOverrideByName) > 0 {
		mergedSourceProtos := make([]*descriptorpb.FileDescriptorProto, len(raw.GetProtoFile()))
		for i, fdp := range raw.GetProtoFile() {
			if sfdp, ok := sourceOverrideByName[fdp.GetName()]; ok {
				mergedSourceProtos[i] = sfdp
			} else {
				mergedSourceProtos[i] = fdp
			}
		}
		sourceSet, err = descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
			File: mergedSourceProtos,
		}, baseBuildOpts)
		if err != nil {
			return nil, &Error{
				Reason: err.Error(),
				Err:    ErrInvalidRequest,
			}
		}
	}

	filesSrc := make([]*descriptor.File, 0, len(uniqueTargets))
	filesRt := make([]*descriptor.File, 0, len(uniqueTargets))
	for _, target := range uniqueTargets {
		sf, sOK := sourceSet.FileByPath(target)
		rf, rOK := runtimeSet.FileByPath(target)
		if !sOK || !rOK {
			return nil, &Error{
				File:   target,
				Reason: "hydrated target file missing from descriptor set",
				Err:    ErrInvalidRequest,
			}
		}
		filesSrc = append(filesSrc, sf)
		filesRt = append(filesRt, rf)
	}

	rawClone := proto.Clone(raw).(*pluginpb.CodeGeneratorRequest)
	rawClone.FileToGenerate = uniqueTargets

	return &Request{
		raw:           rawClone,
		params:        ParseParameters(raw.GetParameter()),
		runtimeSet:    runtimeSet,
		sourceSet:     sourceSet,
		filesToGenSrc: filesSrc,
		filesToGenRt:  filesRt,
	}, nil
}

// Proto returns a defensive copy of the underlying CodeGeneratorRequest.
func (r *Request) Proto() *pluginpb.CodeGeneratorRequest {
	if r == nil || r.raw == nil {
		return nil
	}
	return proto.Clone(r.raw).(*pluginpb.CodeGeneratorRequest)
}

// Parameters returns the parsed generator parameter list.
func (r *Request) Parameters() Parameters {
	if r == nil {
		return Parameters{}
	}
	return r.params
}

// CompilerVersion returns a defensive copy of the request's Version, or nil.
func (r *Request) CompilerVersion() *pluginpb.Version {
	if r == nil || r.raw == nil || r.raw.CompilerVersion == nil {
		return nil
	}
	return proto.Clone(r.raw.CompilerVersion).(*pluginpb.Version)
}

// RuntimeSet returns the isolated runtime-retention *descriptor.Set for `proto_file`.
func (r *Request) RuntimeSet() *descriptor.Set {
	if r == nil {
		return nil
	}
	return r.runtimeSet
}

// SourceSet returns the isolated source-retention *descriptor.Set overlaying
// `source_file_descriptors` onto `proto_file`.
func (r *Request) SourceSet() *descriptor.Set {
	if r == nil {
		return nil
	}
	return r.sourceSet
}

// FilesToGenerate returns the target *descriptor.File descriptors from SourceSet()
// in `file_to_generate` order (retaining source-retention options when supplied).
func (r *Request) FilesToGenerate() []*descriptor.File {
	if r == nil {
		return nil
	}
	return slices.Clone(r.filesToGenSrc)
}

// RuntimeFilesToGenerate returns the target *descriptor.File descriptors from
// RuntimeSet() in `file_to_generate` order.
func (r *Request) RuntimeFilesToGenerate() []*descriptor.File {
	if r == nil {
		return nil
	}
	return slices.Clone(r.filesToGenRt)
}

// Comments extracts LeadingDetached, Leading, and Trailing SourceCodeInfo
// comments for desc (checking syntax/edition and package header locations when
// desc is a FileDescriptor).
func (r *Request) Comments(desc protoreflect.Descriptor) Comments {
	return LookupComments(desc)
}

// LookupComments extracts LeadingDetached, Leading, and Trailing SourceCodeInfo
// comments for any protoreflect.Descriptor.
func LookupComments(desc protoreflect.Descriptor) Comments {
	if desc == nil || desc.ParentFile() == nil {
		return Comments{}
	}
	if xtd, ok := desc.(protoreflect.ExtensionTypeDescriptor); ok {
		desc = xtd.Descriptor()
	}
	locs := desc.ParentFile().SourceLocations()
	if _, isFile := desc.(protoreflect.FileDescriptor); isFile {
		for _, path := range []protoreflect.SourcePath{
			{descriptor.PathFileSyntax},
			{descriptor.PathFilePackage},
			nil,
		} {
			loc := locs.ByPath(path)
			if len(loc.LeadingDetachedComments) > 0 || loc.LeadingComments != "" || loc.TrailingComments != "" {
				return Comments{
					LeadingDetached: slices.Clone(loc.LeadingDetachedComments),
					Leading:         loc.LeadingComments,
					Trailing:        loc.TrailingComments,
				}
			}
		}
		return Comments{}
	}
	loc := locs.ByPath(SourcePath(desc))
	return Comments{
		LeadingDetached: slices.Clone(loc.LeadingDetachedComments),
		Leading:         loc.LeadingComments,
		Trailing:        loc.TrailingComments,
	}
}

// SourcePath computes the canonical FileDescriptorProto path (for example
// `[4, 0, 2, 1]` for the second field of the first top-level message) for desc,
// even when SourceCodeInfo was omitted from the request.
func SourcePath(desc protoreflect.Descriptor) protoreflect.SourcePath {
	if desc == nil || desc.ParentFile() == nil {
		return nil
	}
	if xtd, ok := desc.(protoreflect.ExtensionTypeDescriptor); ok {
		desc = xtd.Descriptor()
	}
	if _, isFile := desc.(protoreflect.FileDescriptor); isFile {
		return nil
	}
	parent := desc.Parent()
	if parent == nil {
		return nil
	}
	prefix := SourcePath(parent)
	idx := int32(desc.Index())
	switch d := desc.(type) {
	case protoreflect.MessageDescriptor:
		if _, pIsFile := parent.(protoreflect.FileDescriptor); pIsFile {
			return append(prefix, descriptor.PathFileMessageType, idx)
		}
		return append(prefix, descriptor.PathMessageNestedType, idx)
	case protoreflect.FieldDescriptor:
		if d.IsExtension() {
			if _, pIsFile := parent.(protoreflect.FileDescriptor); pIsFile {
				return append(prefix, descriptor.PathFileExtension, idx)
			}
			return append(prefix, descriptor.PathMessageExtension, idx)
		}
		return append(prefix, descriptor.PathMessageField, idx)
	case protoreflect.OneofDescriptor:
		return append(prefix, descriptor.PathMessageOneofDecl, idx)
	case protoreflect.EnumDescriptor:
		if _, pIsFile := parent.(protoreflect.FileDescriptor); pIsFile {
			return append(prefix, descriptor.PathFileEnumType, idx)
		}
		return append(prefix, descriptor.PathMessageEnumType, idx)
	case protoreflect.EnumValueDescriptor:
		return append(prefix, descriptor.PathEnumValue, idx)
	case protoreflect.ServiceDescriptor:
		return append(prefix, descriptor.PathFileService, idx)
	case protoreflect.MethodDescriptor:
		return append(prefix, descriptor.PathServiceMethod, idx)
	default:
		return nil
	}
}
