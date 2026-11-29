package descriptor

import (
	"cmp"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/edition"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

const featureSetEnforceProtoLimitsTag protowire.Number = 9

// StripSourceRetention returns a cloned FileDescriptorProto projected to runtime
// retention by recursively clearing every field marked `retention = RETENTION_SOURCE`
// (including FeatureSet.enforce_proto_limits, empty descriptor.proto *Options
// pruning, and SourceCodeInfo stripped_paths location filtering).
func StripSourceRetention(
	fdp *descriptorpb.FileDescriptorProto,
	resolver protoregistry.ExtensionTypeResolver,
) *descriptorpb.FileDescriptorProto {
	if fdp == nil {
		return nil
	}
	effResolver := combinedExtensionResolver{
		primary:  resolver,
		fallback: edition.BuiltInExtensionResolver(),
	}

	// Re-marshal and unmarshal through effResolver so custom option and feature
	// extensions sitting in unknown fields become known typed extensions prior
	// to schema-aware retention inspection.
	cloned := hydrateExtensionsOnProto(fdp, effResolver)

	var strippedPaths [][]int32
	stripMessageSourceRetention(cloned.ProtoReflect(), nil, &strippedPaths)

	if cloned.SourceCodeInfo != nil && len(strippedPaths) > 0 {
		locs := cloned.SourceCodeInfo.Location
		kept := make([]*descriptorpb.SourceCodeInfo_Location, 0, len(locs))
		for _, loc := range locs {
			if !hasAnyPrefix(loc.GetPath(), strippedPaths) {
				kept = append(kept, loc)
			}
		}
		cloned.SourceCodeInfo.Location = kept
	}
	return cloned
}

// HydrateOptions resolves unknown extension fields inside fdp's *Options
// submessages (and nested FeatureSets) in place against resolver backed by
// built-in language FeatureSet extensions, performing zero allocations on
// options messages without unknown extension bytes.
func HydrateOptions(
	fdp *descriptorpb.FileDescriptorProto,
	resolver protoregistry.ExtensionTypeResolver,
) {
	if fdp == nil {
		return
	}
	effResolver := combinedExtensionResolver{
		primary:  resolver,
		fallback: edition.BuiltInExtensionResolver(),
	}
	hydrateMsg := func(m proto.Message) {
		if m == nil || !hasUnknownExtensionFields(m.ProtoReflect()) {
			return
		}
		wire, err := proto.MarshalOptions{AllowPartial: true, Deterministic: true}.Marshal(m)
		if err != nil {
			return
		}
		proto.Reset(m)
		_ = (proto.UnmarshalOptions{AllowPartial: true, Resolver: effResolver}).Unmarshal(wire, m)
	}
	hydrateEnum := func(edp *descriptorpb.EnumDescriptorProto) {
		if edp == nil {
			return
		}
		if opts := edp.GetOptions(); opts != nil {
			hydrateMsg(opts)
		}
		for _, ev := range edp.GetValue() {
			if opts := ev.GetOptions(); opts != nil {
				hydrateMsg(opts)
			}
		}
	}
	var walkMsg func(mdp *descriptorpb.DescriptorProto)
	walkMsg = func(mdp *descriptorpb.DescriptorProto) {
		if mdp == nil {
			return
		}
		if opts := mdp.GetOptions(); opts != nil {
			hydrateMsg(opts)
		}
		for _, fld := range mdp.GetField() {
			if opts := fld.GetOptions(); opts != nil {
				hydrateMsg(opts)
			}
		}
		for _, xdp := range mdp.GetExtension() {
			if opts := xdp.GetOptions(); opts != nil {
				hydrateMsg(opts)
			}
		}
		for _, odp := range mdp.GetOneofDecl() {
			if opts := odp.GetOptions(); opts != nil {
				hydrateMsg(opts)
			}
		}
		for _, er := range mdp.GetExtensionRange() {
			if opts := er.GetOptions(); opts != nil {
				hydrateMsg(opts)
			}
		}
		for _, edp := range mdp.GetEnumType() {
			hydrateEnum(edp)
		}
		for _, nested := range mdp.GetNestedType() {
			walkMsg(nested)
		}
	}

	if opts := fdp.GetOptions(); opts != nil {
		hydrateMsg(opts)
	}
	for _, edp := range fdp.GetEnumType() {
		hydrateEnum(edp)
	}
	for _, xdp := range fdp.GetExtension() {
		if opts := xdp.GetOptions(); opts != nil {
			hydrateMsg(opts)
		}
	}
	for _, mdp := range fdp.GetMessageType() {
		walkMsg(mdp)
	}
	for _, sdp := range fdp.GetService() {
		if opts := sdp.GetOptions(); opts != nil {
			hydrateMsg(opts)
		}
		for _, meth := range sdp.GetMethod() {
			if opts := meth.GetOptions(); opts != nil {
				hydrateMsg(opts)
			}
		}
	}
}

func hydrateExtensionsOnProto(
	fdp *descriptorpb.FileDescriptorProto,
	resolver protoregistry.ExtensionTypeResolver,
) *descriptorpb.FileDescriptorProto {
	wire, err := proto.MarshalOptions{AllowPartial: true, Deterministic: true}.Marshal(fdp)
	if err != nil {
		return proto.Clone(fdp).(*descriptorpb.FileDescriptorProto)
	}
	out := &descriptorpb.FileDescriptorProto{}
	unmarshalOpts := proto.UnmarshalOptions{
		AllowPartial: true,
		Resolver:     resolver,
	}
	if err := unmarshalOpts.Unmarshal(wire, out); err != nil {
		return proto.Clone(fdp).(*descriptorpb.FileDescriptorProto)
	}
	return out
}

func stripMessageSourceRetention(
	m protoreflect.Message,
	path []int32,
	strippedPaths *[][]int32,
) {
	// Handle google.protobuf.FeatureSet field 9 (enforce_proto_limits), which has
	// RETENTION_SOURCE in descriptor.proto even when descriptorpb stores tag 9 in
	// unknown fields.
	if fs, ok := m.Interface().(*descriptorpb.FeatureSet); ok {
		if _, hasLimits := edition.GetEnforceProtoLimits(fs); hasLimits {
			edition.ClearEnforceProtoLimits(fs)
			*strippedPaths = append(*strippedPaths, append(slices.Clone(path), int32(featureSetEnforceProtoLimitsTag)))
		}
	}

	var populated []protoreflect.FieldDescriptor
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		populated = append(populated, fd)
		return true
	})
	slices.SortFunc(populated, func(a, b protoreflect.FieldDescriptor) int {
		return cmp.Compare(a.Number(), b.Number())
	})

	marshalOpts := proto.MarshalOptions{AllowPartial: true}

	for _, fd := range populated {
		fieldPath := append(slices.Clone(path), int32(fd.Number()))
		if isSourceRetentionField(fd) {
			m.Clear(fd)
			*strippedPaths = append(*strippedPaths, fieldPath)
			continue
		}

		// Only TYPE_MESSAGE fields are descended into (TYPE_GROUP custom options
		// and TYPE_BYTES Any.value payloads are intentionally not traversed).
		if fd.Kind() != protoreflect.MessageKind {
			continue
		}

		if fd.IsMap() {
			// Map entries are repeated MapEntry messages; strip message values
			// without ever deleting emptied map entries. Sort keys in deterministic
			// wire order so element index i matches the hydrated MapEntry index.
			if fd.MapValue().Kind() != protoreflect.MessageKind {
				continue
			}
			mv := m.Mutable(fd).Map()
			var keys []protoreflect.MapKey
			mv.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
				keys = append(keys, k)
				return true
			})
			slices.SortFunc(keys, func(a, b protoreflect.MapKey) int {
				return CompareMapKeys(fd.MapKey().Kind(), a, b)
			})
			for i, k := range keys {
				valMsg := mv.Get(k).Message()
				childClone := valMsg.New()
				proto.Merge(childClone.Interface(), valMsg.Interface())
				elemValPath := append(slices.Clone(fieldPath), int32(i), 2)
				stripMessageSourceRetention(childClone, elemValPath, strippedPaths)
				mv.Set(k, protoreflect.ValueOfMessage(childClone))
			}
			continue
		}

		if fd.IsList() {
			list := m.Mutable(fd).List()
			for i := range list.Len() {
				elemPath := append(slices.Clone(fieldPath), int32(i))
				elemMsg := list.Get(i).Message()
				stripMessageSourceRetention(elemMsg, elemPath, strippedPaths)
			}
			continue
		}

		// Singular TYPE_MESSAGE field.
		child := m.Mutable(fd).Message()
		wasNonEmptyDescriptorOptions := isDescriptorOptionsMessage(child.Descriptor()) &&
			marshalOpts.Size(child.Interface()) > 0

		stripMessageSourceRetention(child, fieldPath, strippedPaths)

		if wasNonEmptyDescriptorOptions && marshalOpts.Size(child.Interface()) == 0 {
			m.Clear(fd)
			*strippedPaths = append(*strippedPaths, fieldPath)
		}
	}
}

func isSourceRetentionField(fd protoreflect.FieldDescriptor) bool {
	fopts, ok := fd.Options().(*descriptorpb.FieldOptions)
	if !ok || fopts == nil {
		return false
	}
	return fopts.GetRetention() == descriptorpb.FieldOptions_RETENTION_SOURCE
}

func isDescriptorOptionsMessage(md protoreflect.MessageDescriptor) bool {
	if md == nil {
		return false
	}
	pf := md.ParentFile()
	if pf == nil || pf.Path() != "google/protobuf/descriptor.proto" {
		return false
	}
	return strings.HasSuffix(string(md.Name()), "Options")
}

func hasAnyPrefix(locPath []int32, prefixes [][]int32) bool {
	for _, p := range prefixes {
		if len(locPath) >= len(p) && slices.Equal(locPath[:len(p)], p) {
			return true
		}
	}
	return false
}

// CompareMapKeys orders two Protocol Buffers map keys deterministically by
// scalar kind (`false < true`, signed numeric `<`, unsigned numeric `<`,
// lexicographic UTF-8 `<`).
func CompareMapKeys(kind protoreflect.Kind, a, b protoreflect.MapKey) int {
	switch kind {
	case protoreflect.BoolKind:
		ab, bb := a.Bool(), b.Bool()
		if ab == bb {
			return 0
		}
		if !ab && bb {
			return -1
		}
		return 1
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return cmp.Compare(a.Int(), b.Int())
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return cmp.Compare(a.Uint(), b.Uint())
	case protoreflect.StringKind:
		return cmp.Compare(a.String(), b.String())
	default:
		return 0
	}
}

type combinedExtensionResolver struct {
	primary  protoregistry.ExtensionTypeResolver
	fallback protoregistry.ExtensionTypeResolver
}

func (c combinedExtensionResolver) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	if c.primary != nil {
		if xt, err := c.primary.FindExtensionByName(field); err == nil {
			return xt, nil
		}
	}
	if c.fallback != nil {
		return c.fallback.FindExtensionByName(field)
	}
	return nil, protoregistry.NotFound
}

func (c combinedExtensionResolver) FindExtensionByNumber(
	message protoreflect.FullName,
	field protoreflect.FieldNumber,
) (protoreflect.ExtensionType, error) {
	if c.primary != nil {
		if xt, err := c.primary.FindExtensionByNumber(message, field); err == nil {
			return xt, nil
		}
	}
	if c.fallback != nil {
		return c.fallback.FindExtensionByNumber(message, field)
	}
	return nil, protoregistry.NotFound
}
