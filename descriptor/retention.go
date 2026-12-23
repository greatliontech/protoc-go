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

const (
	featureSetEnforceProtoLimitsTag protowire.Number = 9
	maxDescriptorMessageDepth                        = 128
)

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
	stripMessageSourceRetention(cloned.ProtoReflect(), nil, &strippedPaths, effResolver, 0)

	if cloned.SourceCodeInfo != nil && len(strippedPaths) > 0 {
		trie := buildPathPrefixTrie(strippedPaths)
		locs := cloned.SourceCodeInfo.Location
		kept := make([]*descriptorpb.SourceCodeInfo_Location, 0, len(locs))
		for _, loc := range locs {
			if !trie.matchesPrefix(loc.GetPath()) {
				kept = append(kept, loc)
			}
		}
		cloned.SourceCodeInfo.Location = kept
	}
	return cloned
}

// HydrateOptions resolves unknown or stale pre-hydrated extension fields inside
// fdp's *Options submessages (and nested FeatureSets) in place against resolver
// backed by built-in language FeatureSet extensions, performing zero allocations
// when no unknown or mismatched extension descriptors are present.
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
	scanner := newUnknownExtScanner()
	hydrateMsg := func(m proto.Message) {
		hydrateMessageInPlace(m, effResolver, scanner)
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
	var walkMsg func(mdp *descriptorpb.DescriptorProto, depth int)
	walkMsg = func(mdp *descriptorpb.DescriptorProto, depth int) {
		if mdp == nil || depth > maxDescriptorMessageDepth {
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
			walkMsg(nested, depth+1)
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
		walkMsg(mdp, 0)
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

// UnmarshalResilient unmarshals wire into dst using resolver without allowing
// a single malformed field or extension (such as invalid UTF-8 in a verified
// string option) to prevent hydration of sibling fields. Any offending field
// chunk is preserved verbatim in dst's unknown fields.
func UnmarshalResilient(
	wire []byte,
	dst proto.Message,
	resolver protoregistry.ExtensionTypeResolver,
) {
	if dst == nil || len(wire) == 0 {
		return
	}
	effResolver := resolver
	if effResolver == nil {
		effResolver = (*Types)(nil)
	}
	unmarshalResilientReflect(dst.ProtoReflect(), wire, effResolver, 0)
}

func hydrateMessageInPlace(m proto.Message, resolver protoregistry.ExtensionTypeResolver, scanner *unknownExtScanner) {
	if m == nil || !scanner.has(m.ProtoReflect(), resolver) {
		return
	}
	wire, err := proto.MarshalOptions{AllowPartial: true, Deterministic: true}.Marshal(m)
	if err != nil {
		return
	}
	effResolver := resolver
	if effResolver == nil {
		effResolver = (*Types)(nil)
	}
	dst := m.ProtoReflect().New().Interface()
	if err := (proto.UnmarshalOptions{AllowPartial: true, Resolver: effResolver}).Unmarshal(wire, dst); err != nil {
		dst = m.ProtoReflect().New().Interface()
		unmarshalResilientReflect(dst.ProtoReflect(), wire, effResolver, 0)
	}
	proto.Reset(m)
	proto.Merge(m, dst)
}

func unmarshalResilientReflect(
	dst protoreflect.Message,
	wire []byte,
	resolver protoregistry.ExtensionTypeResolver,
	depth int,
) {
	if len(wire) == 0 {
		return
	}
	tmp := dst.New()
	uopts := proto.UnmarshalOptions{
		AllowPartial: true,
		Resolver:     resolver,
	}
	mergeOpts := proto.UnmarshalOptions{
		AllowPartial: true,
		Merge:        true,
		Resolver:     resolver,
	}
	if err := uopts.Unmarshal(wire, tmp.Interface()); err == nil {
		if err := mergeOpts.Unmarshal(wire, dst.Interface()); err != nil {
			proto.Merge(dst.Interface(), tmp.Interface())
		}
		return
	}

	md := dst.Descriptor()
	if IsMessageSetDescriptor(md) {
		unmarshalMessageSetResilient(dst, wire, resolver, depth)
		return
	}
	if depth >= maxDescriptorMessageDepth {
		dst.SetUnknown(append(dst.GetUnknown(), wire...))
		return
	}

	for len(wire) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(wire)
		if tagLen < 0 {
			dst.SetUnknown(append(dst.GetUnknown(), wire...))
			return
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, wire[tagLen:])
		if valLen < 0 {
			dst.SetUnknown(append(dst.GetUnknown(), wire...))
			return
		}
		chunk := wire[:tagLen+valLen]
		wire = wire[tagLen+valLen:]

		probe := dst.New()
		if err := uopts.Unmarshal(chunk, probe.Interface()); err == nil {
			if err := mergeOpts.Unmarshal(chunk, dst.Interface()); err == nil {
				continue
			}
		}

		fd := lookupFieldOrExt(md, num, resolver)
		if fd != nil {
			switch {
			case fd.IsMap() && fd.MapValue().Kind() == protoreflect.MessageKind && wtyp == protowire.BytesType:
				if entryWire, n := protowire.ConsumeBytes(chunk[tagLen:]); n >= 0 {
					if unmarshalMapEntryResilient(dst, fd, entryWire, uopts, resolver, depth) {
						continue
					}
				}
			case fd.Kind() == protoreflect.MessageKind && !fd.IsMap() && wtyp == protowire.BytesType:
				if subWire, n := protowire.ConsumeBytes(chunk[tagLen:]); n >= 0 {
					if fd.IsList() {
						list := dst.Mutable(fd).List()
						elem := list.NewElement()
						unmarshalResilientReflect(elem.Message(), subWire, resolver, depth+1)
						list.Append(elem)
					} else {
						unmarshalResilientReflect(dst.Mutable(fd).Message(), subWire, resolver, depth+1)
					}
					continue
				}
			case fd.Kind() == protoreflect.GroupKind && !fd.IsMap() && wtyp == protowire.StartGroupType:
				if subWire, n := protowire.ConsumeGroup(num, chunk[tagLen:]); n >= 0 {
					if fd.IsList() {
						list := dst.Mutable(fd).List()
						elem := list.NewElement()
						unmarshalResilientReflect(elem.Message(), subWire, resolver, depth+1)
						list.Append(elem)
					} else {
						unmarshalResilientReflect(dst.Mutable(fd).Message(), subWire, resolver, depth+1)
					}
					continue
				}
			}
		}
		dst.SetUnknown(append(dst.GetUnknown(), chunk...))
	}
}

func unmarshalMapEntryResilient(
	dst protoreflect.Message,
	fd protoreflect.FieldDescriptor,
	entryWire []byte,
	uopts proto.UnmarshalOptions,
	resolver protoregistry.ExtensionTypeResolver,
	depth int,
) bool {
	var keyWire []byte
	var valChunks [][]byte
	rest := entryWire
	for len(rest) > 0 {
		snum, swtyp, stagLen := protowire.ConsumeTag(rest)
		if stagLen < 0 {
			return false
		}
		svalLen := protowire.ConsumeFieldValue(snum, swtyp, rest[stagLen:])
		if svalLen < 0 {
			return false
		}
		schunk := rest[:stagLen+svalLen]
		rest = rest[stagLen+svalLen:]
		switch {
		case snum == 1:
			keyWire = append(keyWire, schunk...)
		case snum == 2 && swtyp == protowire.BytesType:
			sub, n := protowire.ConsumeBytes(schunk[stagLen:])
			if n < 0 {
				return false
			}
			valChunks = append(valChunks, sub)
		}
	}
	entryMsg := NewMessage(fd.Message())
	if len(keyWire) > 0 {
		if err := uopts.Unmarshal(keyWire, entryMsg.Interface()); err != nil {
			return false
		}
	}
	mk := entryMsg.Get(fd.MapKey()).MapKey()
	mv := dst.Mutable(fd).Map()
	valMsg := mv.NewValue().Message()
	for _, sub := range valChunks {
		unmarshalResilientReflect(valMsg, sub, resolver, depth+1)
	}
	mv.Set(mk, protoreflect.ValueOfMessage(valMsg))
	return true
}

func unmarshalMessageSetResilient(
	dst protoreflect.Message,
	wire []byte,
	resolver protoregistry.ExtensionTypeResolver,
	depth int,
) {
	md := dst.Descriptor()
	for len(wire) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(wire)
		if tagLen < 0 {
			return
		}
		wire = wire[tagLen:]
		if num != msFieldItem || wtyp != protowire.StartGroupType {
			valLen := protowire.ConsumeFieldValue(num, wtyp, wire)
			if valLen < 0 {
				return
			}
			wire = wire[valLen:]
			continue
		}
		typeID, payload, consumed, err := consumeMessageSetItemGroup(wire)
		if err != nil {
			return
		}
		wire = wire[consumed:]
		if typeID == 0 {
			continue
		}
		var xd protoreflect.ExtensionTypeDescriptor
		if md.ExtensionRanges().Has(typeID) && resolver != nil {
			if xt, findErr := resolver.FindExtensionByNumber(md.FullName(), typeID); findErr == nil && xt != nil {
				cand := xt.TypeDescriptor()
				if cand.Kind() == protoreflect.MessageKind && !cand.IsList() && !cand.IsMap() {
					xd = cand
				}
			}
		}
		if xd == nil || depth >= maxDescriptorMessageDepth {
			unk := dst.GetUnknown()
			unk = protowire.AppendTag(unk, typeID, protowire.BytesType)
			unk = protowire.AppendBytes(unk, payload)
			dst.SetUnknown(unk)
			continue
		}
		unmarshalResilientReflect(dst.Mutable(xd).Message(), payload, resolver, depth+1)
	}
}

func lookupFieldOrExt(
	md protoreflect.MessageDescriptor,
	num protowire.Number,
	resolver protoregistry.ExtensionTypeResolver,
) protoreflect.FieldDescriptor {
	if fd := md.Fields().ByNumber(num); fd != nil {
		return fd
	}
	if resolver != nil {
		if xt, err := resolver.FindExtensionByNumber(md.FullName(), num); err == nil && xt != nil {
			return xt.TypeDescriptor()
		}
	}
	return nil
}

func hydrateExtensionsOnProto(
	fdp *descriptorpb.FileDescriptorProto,
	resolver protoregistry.ExtensionTypeResolver,
) *descriptorpb.FileDescriptorProto {
	wire, err := proto.MarshalOptions{AllowPartial: true, Deterministic: true}.Marshal(fdp)
	if err != nil {
		cloned := proto.Clone(fdp).(*descriptorpb.FileDescriptorProto)
		HydrateOptions(cloned, resolver)
		return cloned
	}
	out := &descriptorpb.FileDescriptorProto{}
	unmarshalOpts := proto.UnmarshalOptions{
		AllowPartial: true,
		Resolver:     resolver,
	}
	if err := unmarshalOpts.Unmarshal(wire, out); err != nil {
		cloned := proto.Clone(fdp).(*descriptorpb.FileDescriptorProto)
		HydrateOptions(cloned, resolver)
		return cloned
	}
	return out
}

func stripMessageSourceRetention(
	m protoreflect.Message,
	path []int32,
	strippedPaths *[][]int32,
	resolver protoregistry.ExtensionTypeResolver,
	depth int,
) {
	if depth > maxDescriptorMessageDepth {
		return
	}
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
				stripMessageSourceRetention(childClone, elemValPath, strippedPaths, resolver, depth+1)
				mv.Set(k, protoreflect.ValueOfMessage(childClone))
			}
			continue
		}

		if fd.IsList() {
			list := m.Mutable(fd).List()
			for i := range list.Len() {
				elemPath := append(slices.Clone(fieldPath), int32(i))
				elemMsg := list.Get(i).Message()
				stripMessageSourceRetention(elemMsg, elemPath, strippedPaths, resolver, depth+1)
			}
			continue
		}

		// Singular TYPE_MESSAGE field.
		child := m.Mutable(fd).Message()
		wasNonEmptyDescriptorOptions := isDescriptorOptionsMessage(child.Descriptor()) &&
			marshalOpts.Size(child.Interface()) > 0

		stripMessageSourceRetention(child, fieldPath, strippedPaths, resolver, depth+1)

		if wasNonEmptyDescriptorOptions && marshalOpts.Size(child.Interface()) == 0 {
			m.Clear(fd)
			*strippedPaths = append(*strippedPaths, fieldPath)
		}
	}

	// Also strip any RETENTION_SOURCE field or extension that remained in raw
	// unknown bytes (for example after a malformed scalar failed hydration).
	if raw := m.GetUnknown(); len(raw) > 0 {
		if updated, changed := stripUnknownWireSourceRetention(m.Descriptor(), raw, path, strippedPaths, resolver, depth); changed {
			m.SetUnknown(updated)
		}
	}
}

func stripUnknownWireSourceRetention(
	md protoreflect.MessageDescriptor,
	raw []byte,
	path []int32,
	strippedPaths *[][]int32,
	resolver protoregistry.ExtensionTypeResolver,
	depth int,
) ([]byte, bool) {
	if len(raw) == 0 || md == nil || depth > maxDescriptorMessageDepth {
		return raw, false
	}
	isFeatureSet := md.FullName() == "google.protobuf.FeatureSet"
	isMessageSet := IsMessageSetDescriptor(md)
	var kept []byte
	changed := false
	seenStripped := make(map[protowire.Number]bool)
	var listCounts map[protowire.Number]int32
	rest := raw
	for len(rest) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(rest)
		if tagLen < 0 {
			if changed {
				kept = append(kept, rest...)
			}
			break
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, rest[tagLen:])
		if valLen < 0 {
			if changed {
				kept = append(kept, rest...)
			}
			break
		}
		chunk := rest[:tagLen+valLen]
		rest = rest[tagLen+valLen:]
		markChanged := func() {
			if !changed {
				consumedPrefix := len(raw) - len(rest) - len(chunk)
				kept = make([]byte, 0, len(raw))
				kept = append(kept, raw[:consumedPrefix]...)
				changed = true
			}
		}

		if isFeatureSet && num == featureSetEnforceProtoLimitsTag {
			markChanged()
			if !seenStripped[num] {
				seenStripped[num] = true
				*strippedPaths = append(*strippedPaths, append(slices.Clone(path), int32(num)))
			}
			continue
		}

		if isMessageSet && num == msFieldItem && wtyp == protowire.StartGroupType {
			typeID, payload, _, itemErr := consumeMessageSetItemGroup(chunk[tagLen:])
			if itemErr == nil && typeID != 0 {
				itemFD := lookupFieldOrExt(md, typeID, resolver)
				if itemFD != nil && isSourceRetentionField(itemFD) {
					markChanged()
					if !seenStripped[typeID] {
						seenStripped[typeID] = true
						*strippedPaths = append(*strippedPaths, append(slices.Clone(path), int32(typeID)))
					}
					continue
				}
				if itemFD != nil && itemFD.Kind() == protoreflect.MessageKind && !itemFD.IsList() && !itemFD.IsMap() {
					newPayload, subChanged := stripUnknownWireSourceRetention(
						itemFD.Message(),
						payload,
						append(slices.Clone(path), int32(typeID)),
						strippedPaths,
						resolver,
						depth+1,
					)
					if subChanged {
						markChanged()
						kept = appendMessageSetItem(kept, typeID, newPayload)
						continue
					}
				}
			}
		}

		fd := lookupFieldOrExt(md, num, resolver)
		if fd != nil && isSourceRetentionField(fd) {
			markChanged()
			if !seenStripped[num] {
				seenStripped[num] = true
				*strippedPaths = append(*strippedPaths, append(slices.Clone(path), int32(num)))
			}
			continue
		}

		// Descend into length-delimited TYPE_MESSAGE payloads (and MapEntry message values).
		if fd != nil && wtyp == protowire.BytesType && fd.Kind() == protoreflect.MessageKind {
			if subWire, n := protowire.ConsumeBytes(chunk[tagLen:]); n >= 0 {
				fieldPath := append(slices.Clone(path), int32(num))
				if fd.IsMap() {
					if fd.MapValue().Kind() == protoreflect.MessageKind {
						if listCounts == nil {
							listCounts = make(map[protowire.Number]int32)
						}
						entryIdx := listCounts[num]
						listCounts[num] = entryIdx + 1
						newEntry, entryChanged := stripUnknownMapEntryWire(
							fd.MapValue().Message(),
							subWire,
							append(fieldPath, entryIdx),
							strippedPaths,
							resolver,
							depth+1,
						)
						if entryChanged {
							markChanged()
							kept = protowire.AppendTag(kept, num, protowire.BytesType)
							kept = protowire.AppendBytes(kept, newEntry)
							continue
						}
					}
				} else {
					childPath := fieldPath
					if fd.IsList() {
						if listCounts == nil {
							listCounts = make(map[protowire.Number]int32)
						}
						idx := listCounts[num]
						listCounts[num] = idx + 1
						childPath = append(fieldPath, idx)
					}
					newSub, subChanged := stripUnknownWireSourceRetention(
						fd.Message(),
						subWire,
						childPath,
						strippedPaths,
						resolver,
						depth+1,
					)
					if subChanged {
						markChanged()
						if isDescriptorOptionsMessage(fd.Message()) && len(subWire) > 0 && len(newSub) == 0 {
							*strippedPaths = append(*strippedPaths, childPath)
							continue
						}
						kept = protowire.AppendTag(kept, num, protowire.BytesType)
						kept = protowire.AppendBytes(kept, newSub)
						continue
					}
				}
			}
		}

		if changed {
			kept = append(kept, chunk...)
		}
	}
	if !changed {
		return raw, false
	}
	return kept, true
}

func stripUnknownMapEntryWire(
	valMD protoreflect.MessageDescriptor,
	entryWire []byte,
	entryPath []int32,
	strippedPaths *[][]int32,
	resolver protoregistry.ExtensionTypeResolver,
	depth int,
) ([]byte, bool) {
	if len(entryWire) == 0 || valMD == nil || depth > maxDescriptorMessageDepth {
		return entryWire, false
	}
	var kept []byte
	changed := false
	rest := entryWire
	valPath := append(slices.Clone(entryPath), 2)
	for len(rest) > 0 {
		snum, swtyp, stagLen := protowire.ConsumeTag(rest)
		if stagLen < 0 {
			if changed {
				kept = append(kept, rest...)
			}
			break
		}
		svalLen := protowire.ConsumeFieldValue(snum, swtyp, rest[stagLen:])
		if svalLen < 0 {
			if changed {
				kept = append(kept, rest...)
			}
			break
		}
		schunk := rest[:stagLen+svalLen]
		rest = rest[stagLen+svalLen:]
		if snum == 2 && swtyp == protowire.BytesType {
			if valWire, n := protowire.ConsumeBytes(schunk[stagLen:]); n >= 0 {
				newVal, valChanged := stripUnknownWireSourceRetention(valMD, valWire, valPath, strippedPaths, resolver, depth+1)
				if valChanged {
					if !changed {
						consumedPrefix := len(entryWire) - len(rest) - len(schunk)
						kept = make([]byte, 0, len(entryWire))
						kept = append(kept, entryWire[:consumedPrefix]...)
						changed = true
					}
					kept = protowire.AppendTag(kept, 2, protowire.BytesType)
					kept = protowire.AppendBytes(kept, newVal)
					continue
				}
			}
		}
		if changed {
			kept = append(kept, schunk...)
		}
	}
	if !changed {
		return entryWire, false
	}
	return kept, true
}

type pathPrefixTrie struct {
	terminal bool
	children map[int32]*pathPrefixTrie
}

func buildPathPrefixTrie(prefixes [][]int32) *pathPrefixTrie {
	root := &pathPrefixTrie{}
	for _, p := range prefixes {
		cur := root
		for _, seg := range p {
			if cur.terminal {
				break
			}
			if cur.children == nil {
				cur.children = make(map[int32]*pathPrefixTrie, 2)
			}
			nxt := cur.children[seg]
			if nxt == nil {
				nxt = &pathPrefixTrie{}
				cur.children[seg] = nxt
			}
			cur = nxt
		}
		cur.terminal = true
		cur.children = nil
	}
	return root
}

func (t *pathPrefixTrie) matchesPrefix(locPath []int32) bool {
	cur := t
	for _, seg := range locPath {
		if cur.terminal {
			return true
		}
		if cur.children == nil {
			return false
		}
		cur = cur.children[seg]
		if cur == nil {
			return false
		}
	}
	return cur.terminal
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
		if xt, err := c.primary.FindExtensionByName(field); err == nil && xt != nil {
			return xt, nil
		}
	}
	if c.fallback != nil {
		if xt, err := c.fallback.FindExtensionByName(field); err == nil && xt != nil {
			return xt, nil
		}
	}
	return nil, protoregistry.NotFound
}

func (c combinedExtensionResolver) FindExtensionByNumber(
	message protoreflect.FullName,
	field protoreflect.FieldNumber,
) (protoreflect.ExtensionType, error) {
	if c.primary != nil {
		if xt, err := c.primary.FindExtensionByNumber(message, field); err == nil && xt != nil {
			return xt, nil
		}
	}
	if c.fallback != nil {
		if xt, err := c.fallback.FindExtensionByNumber(message, field); err == nil && xt != nil {
			return xt, nil
		}
	}
	return nil, protoregistry.NotFound
}
