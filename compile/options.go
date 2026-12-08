package compile

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

type schemaExtResolver struct {
	cs *compilerState
}

func (r schemaExtResolver) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	if r.cs != nil {
		if xt := r.cs.lookupExtensionType(field); xt != nil {
			return xt, nil
		}
	}
	return wkt.Types().FindExtensionByName(field)
}

func (r schemaExtResolver) FindExtensionByNumber(
	message protoreflect.FullName,
	field protoreflect.FieldNumber,
) (protoreflect.ExtensionType, error) {
	if r.cs != nil {
		if byNum := r.cs.extsDescByMsgNum[message]; byNum != nil {
			if xd := byNum[field]; xd != nil {
				if xt := r.cs.lookupExtensionType(xd.FullName()); xt != nil {
					return xt, nil
				}
			}
		}
	}
	return wkt.Types().FindExtensionByNumber(message, field)
}

func (cs *compilerState) extResolverForOptions() protoregistry.ExtensionTypeResolver {
	return schemaExtResolver{cs: cs}
}

// snapshotExtResolver is a self-contained copy of cs's extension maps that does
// not retain a reference to *compilerState after Compile returns.
type snapshotExtResolver struct {
	byName   map[protoreflect.FullName]protoreflect.ExtensionType
	byMsgNum map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionType
}

func (r *snapshotExtResolver) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	if r != nil {
		if xt := r.byName[field]; xt != nil {
			return xt, nil
		}
	}
	return wkt.Types().FindExtensionByName(field)
}

func (r *snapshotExtResolver) FindExtensionByNumber(
	message protoreflect.FullName,
	field protoreflect.FieldNumber,
) (protoreflect.ExtensionType, error) {
	if r != nil {
		if byNum := r.byMsgNum[message]; byNum != nil {
			if xt := byNum[field]; xt != nil {
				return xt, nil
			}
		}
	}
	return wkt.Types().FindExtensionByNumber(message, field)
}

func (cs *compilerState) snapshotExtResolver() protoregistry.ExtensionTypeResolver {
	if cs == nil || (len(cs.extsDescByFull) == 0 && len(cs.extTypesByFull) == 0) {
		return wkt.Types()
	}
	byName := make(map[protoreflect.FullName]protoreflect.ExtensionType, max(len(cs.extTypesByFull), len(cs.extsDescByFull)))
	for fn, xt := range cs.extTypesByFull {
		byName[fn] = xt
	}
	for fn, xd := range cs.extsDescByFull {
		if _, ok := byName[fn]; !ok {
			byName[fn] = descriptor.NewExtensionType(xd)
		}
	}
	byMsgNum := make(map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionType, len(cs.extsDescByMsgNum))
	for msgName, nums := range cs.extsDescByMsgNum {
		m := make(map[protoreflect.FieldNumber]protoreflect.ExtensionType, len(nums))
		for num, xd := range nums {
			if xt := byName[xd.FullName()]; xt != nil {
				m[num] = xt
			}
		}
		if len(m) > 0 {
			byMsgNum[msgName] = m
		}
	}
	return &snapshotExtResolver{
		byName:   byName,
		byMsgNum: byMsgNum,
	}
}

func (cs *compilerState) lookupMessageDescriptor(fn protoreflect.FullName) protoreflect.MessageDescriptor {
	if md := cs.msgsDescByFull[fn]; md != nil {
		return md
	}
	if strings.HasPrefix(string(fn), "google.protobuf.") {
		if descFile, ok := wkt.Lookup("google/protobuf/descriptor.proto"); ok {
			if md := findMessageInFile(descFile, fn); md != nil {
				return md
			}
		}
		if anyFile, ok := wkt.Lookup("google/protobuf/any.proto"); ok && fn == anyFullName {
			if md := findMessageInFile(anyFile, fn); md != nil {
				return md
			}
		}
	}
	return nil
}

func (cs *compilerState) lookupOptionsMessageDescriptor(optsMsg proto.Message) protoreflect.MessageDescriptor {
	if optsMsg == nil {
		return nil
	}
	return cs.lookupMessageDescriptor(optsMsg.ProtoReflect().Descriptor().FullName())
}

func (cs *compilerState) lookupExtensionType(fn protoreflect.FullName) protoreflect.ExtensionType {
	if xt := cs.extTypesByFull[fn]; xt != nil {
		return xt
	}
	if xd := cs.extsDescByFull[fn]; xd != nil {
		xt := descriptor.NewExtensionType(xd)
		cs.extTypesByFull[fn] = xt
		return xt
	}
	if xt, err := wkt.Types().FindExtensionByName(fn); err == nil {
		return xt
	}
	return nil
}

func (cs *compilerState) lookupExtensionDescriptor(fn protoreflect.FullName) protoreflect.ExtensionDescriptor {
	if xt := cs.lookupExtensionType(fn); xt != nil {
		return xt.TypeDescriptor()
	}
	return nil
}

func findMessageInFile(fd protoreflect.FileDescriptor, target protoreflect.FullName) protoreflect.MessageDescriptor {
	var walk func(md protoreflect.MessageDescriptor) protoreflect.MessageDescriptor
	walk = func(md protoreflect.MessageDescriptor) protoreflect.MessageDescriptor {
		if md.FullName() == target {
			return md
		}
		nested := md.Messages()
		for i := range nested.Len() {
			if hit := walk(nested.Get(i)); hit != nil {
				return hit
			}
		}
		return nil
	}
	msgs := fd.Messages()
	for i := range msgs.Len() {
		if hit := walk(msgs.Get(i)); hit != nil {
			return hit
		}
	}
	return nil
}

func (cs *compilerState) indexBuiltFileDescriptors(df *descriptor.File) {
	if df == nil || df.IsPlaceholder() {
		return
	}
	indexEnum := func(ed protoreflect.EnumDescriptor) {
		cs.enumsDescByFull[ed.FullName()] = ed
	}
	indexExt := func(xd protoreflect.ExtensionDescriptor) {
		cs.extsDescByFull[xd.FullName()] = xd
		cs.extTypesByFull[xd.FullName()] = descriptor.NewExtensionType(xd)
		if extendee := xd.ContainingMessage(); extendee != nil {
			byNum := cs.extsDescByMsgNum[extendee.FullName()]
			if byNum == nil {
				byNum = make(map[protoreflect.FieldNumber]protoreflect.ExtensionDescriptor)
				cs.extsDescByMsgNum[extendee.FullName()] = byNum
			}
			byNum[xd.Number()] = xd
		}
	}
	for i, enums := 0, df.Enums(); i < enums.Len(); i++ {
		indexEnum(enums.Get(i))
	}
	for i, exts := 0, df.Extensions(); i < exts.Len(); i++ {
		indexExt(exts.Get(i))
	}
	var walkMsg func(md protoreflect.MessageDescriptor)
	walkMsg = func(md protoreflect.MessageDescriptor) {
		cs.msgsDescByFull[md.FullName()] = md
		for i, enums := 0, md.Enums(); i < enums.Len(); i++ {
			indexEnum(enums.Get(i))
		}
		for i, exts := 0, md.Extensions(); i < exts.Len(); i++ {
			indexExt(exts.Get(i))
		}
		for i, nested := 0, md.Messages(); i < nested.Len(); i++ {
			walkMsg(nested.Get(i))
		}
	}
	for i, msgs := 0, df.Messages(); i < msgs.Len(); i++ {
		walkMsg(msgs.Get(i))
	}
}

// evaluateOptionsAndValidateAll runs the two-stage option interpreter,
// pre-order FeatureSet resolution, SourceCodeInfo synthesis + Stage-2 path
// rewriting, per-file descriptor materialization, and post-option semantic/edition
// validation across all files in topological order.
func (cs *compilerState) evaluateOptionsAndValidateAll() {
	for _, low := range cs.filesOrder {
		cs.processFilePhase2(low)
	}
}

func (cs *compilerState) processFilePhase2(low *loweredFile) {
	if low.lf.Prebuilt != nil {
		cs.finalizePrebuiltPhase2(low)
		return
	}
	if low.fromCanonicalWKT {
		return
	}
	low.interpretedPaths = make(map[string][]int32)
	repeatedCounts := make(map[string]int32)

	// 1. Pass 1: Interpret non-extension options (`!name[0].is_extension`),
	// including `features.*` and `features.(pkg.custom_feat).*`.
	cs.interpretFileOptionsPass(low, false, repeatedCounts)

	// Re-adjust `1 to max` message ranges if Pass 1 flipped `message_set_wire_format = true`.
	for _, lm := range low.allMessages {
		if lm.proto.GetOptions().GetMessageSetWireFormat() && !lm.isMessageSetHint {
			lm.isMessageSetHint = true
			for i, rr := range lm.proto.GetReservedRange() {
				if i < len(lm.resRangeIsMax) && lm.resRangeIsMax[i] {
					rr.End = proto.Int32(maxMessageSetExclusive)
				}
			}
			for _, lxr := range lm.extRanges {
				if lxr.isMax {
					lxr.proto.End = proto.Int32(maxMessageSetExclusive)
				}
			}
		}
	}

	// 2. Compile FeatureSetDefaults (including any custom FeatureSet extensions
	// from transitive imports) and resolve all FeatureSets in pre-order.
	compiledDefaults := cs.currentFeatureDefaults()
	cs.resolveFileFeatures(low, compiledDefaults)

	// 3. Build a Stage-1 protoreflect schema for `low` (without registering it in
	// `cs.schemaProtoReg` yet) when `low` contains custom extension options so
	// custom options, nested extensions, MessageSet items, and Any payloads
	// defined in `low` itself are available during Pass 2!
	if lowHasCustomExtensionOptions(low) {
		stageProto := cloneWithoutUninterpretedOptions(low.fdp)
		if stageDF, _ := cs.buildOneDescriptorFile(low, stageProto, compiledDefaults); stageDF != nil {
			cs.indexBuiltFileDescriptors(stageDF)
		}

		// 4. Pass 2: Interpret custom extension options (`name[0].is_extension`).
		cs.interpretFileOptionsPass(low, true, repeatedCounts)
	}
	clearAllUninterpretedOnFileProto(low.fdp)

	// 5. Synthesize Stage-1 SourceCodeInfo and apply Stage-2 option path rewriting.
	if cs.cfg.includeSourceInfo {
		sci := buildStage1SourceCodeInfo(low.lf.Tree)
		rewriteInterpretedOptionPaths(sci, low.interpretedPaths)
		low.fdp.SourceCodeInfo = sci
	}

	// 6. Populate final ReferencedSymbols on annotations, materialize the final
	// *descriptor.File for `low`, register it once in `cs.schemaProtoReg`, and
	// validate/register any custom FeatureSet extensions declared in `low`.
	low.ann.ReferencedSymbols = cs.syms.ReferencedSymbols(low.lf.Path)
	if finalDF, exact := cs.buildOneDescriptorFile(low, proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto), compiledDefaults); finalDF != nil {
		cs.indexBuiltFileDescriptors(finalDF)
		if err := cs.schemaProtoReg.RegisterFile(finalDF); err == nil {
			cs.builtFiles[low.lf.Path] = finalDF
			low.builtExact = exact
		}
	}
	cs.registerFileCustomFeatureExtensions(low)

	// 7. Run post-option semantic, visibility, lifecycle, target, limit, style,
	// debug_redact, and unused-import validations (note: unused imports inspect
	// references recorded across both Pass 1 and Pass 2!).
	cs.validatePostOptions(low)
	// Refresh ReferencedSymbols in case enum-value or option checks recorded any tail refs.
	newRefs := cs.syms.ReferencedSymbols(low.lf.Path)
	if len(newRefs) != len(low.ann.ReferencedSymbols) {
		low.builtExact = false
	}
	low.ann.ReferencedSymbols = newRefs
}

func lowHasCustomExtensionOptions(low *loweredFile) bool {
	for _, site := range low.optionSites {
		if site == nil {
			continue
		}
		for _, entry := range site.entries {
			if parts := entry.proto.GetName(); len(parts) > 0 && parts[0].GetIsExtension() {
				return true
			}
		}
	}
	return false
}

func (cs *compilerState) currentFeatureDefaults() *descriptorpb.FeatureSetDefaults {
	if len(cs.customFeatureExts) == 0 {
		return nil
	}
	defs, err := edition.CompileDefaults(edition.DefaultCompileOptions(), cs.customFeatureExts...)
	if err != nil {
		return nil
	}
	return defs
}

func (cs *compilerState) registerFileCustomFeatureExtensions(low *loweredFile) {
	// Skip built-in WKT feature files already included in DefaultCompileOptions.
	if edition.IsBuiltInFeatureSchemaFile(low.lf.Path) {
		return
	}
	for _, lf := range low.extensions {
		if lf.proto.GetExtendee() != ".google.protobuf.FeatureSet" {
			continue
		}
		xd := cs.lookupExtensionDescriptor(lf.fullName)
		if xd == nil {
			continue
		}
		candidateList := append(slices.Clone(cs.customFeatureExts), xd)
		if _, err := edition.CompileDefaults(edition.DefaultCompileOptions(), candidateList...); err == nil {
			cs.customFeatureExts = candidateList
		}
	}
}

func (cs *compilerState) buildFallbackResolver() descriptor.FallbackResolver {
	if !cs.cfg.includeStd && cs.cfg.descriptors == nil {
		return nil
	}
	return descriptor.FallbackFunc(func(p string) (protoreflect.FileDescriptor, error) {
		if _, inClosure := cs.filesByPath[p]; inClosure {
			return nil, protoregistry.NotFound
		}
		if cs.cfg.includeStd {
			if fd, err := wkt.FallbackResolver().FindFileByPath(p); err == nil {
				return fd, nil
			}
		}
		if cs.cfg.descriptors != nil {
			return cs.cfg.descriptors.FindFileByPath(p)
		}
		return nil, protoregistry.NotFound
	})
}

func (cs *compilerState) finalizePrebuiltPhase2(low *loweredFile) {
	prebuilt := low.lf.Prebuilt
	canReuse := !low.hadError && (cs.cfg.includeSourceInfo || !low.prebuiltHadSCI) && importsMatchBuilt(prebuilt, cs.builtFiles)

	var df *descriptor.File
	if canReuse {
		df = prebuilt
		low.builtExact = true
	} else {
		bopts := descriptor.BuildOptions{
			FeatureDefaults: cs.currentFeatureDefaults(),
			AllowUnstable:   cs.cfg.allowUnstable,
			Fallback:        cs.buildFallbackResolver(),
		}
		rebuilt, err := descriptor.BuildFile(proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto), cs.schemaProtoReg, bopts, low.ann)
		if err != nil {
			cs.addError(low, span.Span{}, CodeSymbolUndefined, err.Error())
			if cs.cfg.resilient {
				df, _ = cs.buildOneDescriptorFile(low, proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto), bopts.FeatureDefaults)
			}
		} else {
			df = rebuilt
			low.builtExact = !low.hadError
		}
	}
	if df != nil {
		cs.indexBuiltFileDescriptors(df)
		_ = cs.schemaProtoReg.RegisterFile(df)
		cs.builtFiles[low.lf.Path] = df
		cs.registerFileCustomFeatureExtensions(low)
	}
}

func (cs *compilerState) buildOneDescriptorFile(
	low *loweredFile,
	fdp *descriptorpb.FileDescriptorProto,
	defaults *descriptorpb.FeatureSetDefaults,
) (*descriptor.File, bool) {
	bopts := descriptor.BuildOptions{
		FeatureDefaults: defaults,
		AllowUnstable:   cs.cfg.allowUnstable,
		Fallback:        cs.buildFallbackResolver(),
	}

	canTryExact := !low.hadError
	if canTryExact {
		for _, dep := range fdp.GetDependency() {
			if _, ok := cs.builtFiles[dep]; !ok {
				if _, fbOK := lookupFallbackFile(bopts.Fallback, dep); !fbOK {
					canTryExact = false
					break
				}
			}
		}
	}
	if canTryExact {
		if df, err := descriptor.BuildFile(fdp, cs.schemaProtoReg, bopts, low.ann); err == nil {
			return df, true
		}
	}
	sanitized := sanitizePartialFileProto(fdp, cs.builtFiles, bopts.Fallback)
	df, err := descriptor.BuildFile(sanitized, cs.schemaProtoReg, bopts, low.ann)
	if err != nil {
		return nil, false
	}
	return df, false
}

func (cs *compilerState) interpretFileOptionsPass(
	low *loweredFile,
	extPass bool,
	repeatedCounts map[string]int32,
) {
	unmarshalOpts := proto.UnmarshalOptions{
		Merge:        true,
		AllowPartial: true,
		Resolver:     new(protoregistry.Types),
	}

	for _, site := range low.optionSites {
		if site == nil || site.optionsMsg == nil {
			continue
		}
		var accumWire []byte
		seenWire := &wireFieldNode{}
		for _, entry := range site.entries {
			parts := entry.proto.GetName()
			if len(parts) == 0 {
				continue
			}
			if parts[0].GetIsExtension() != extPass {
				continue
			}
			if parts[0].GetNamePart() == "uninterpreted_option" {
				cs.addError(low, entry.nameView.Node().Span(), CodeOptionReservedName, "Option must not use reserved name \"uninterpreted_option\".")
				continue
			}
			cs.interpretSingleOption(low, site, entry, &accumWire, seenWire, repeatedCounts)
		}
		if len(accumWire) > 0 {
			if err := unmarshalOpts.Unmarshal(accumWire, site.optionsMsg); err != nil {
				cs.addError(low, span.Span{}, CodeOptionType, fmt.Sprintf("unmarshaling interpreted options: %v", err))
			}
		}
	}
}

func (cs *compilerState) interpretSingleOption(
	low *loweredFile,
	site *optionSite,
	entry rawOptionEntry,
	accumWire *[]byte,
	seenWire *wireFieldNode,
	repeatedCounts map[string]int32,
) {
	parts := entry.proto.GetName()
	curMD := cs.lookupOptionsMessageDescriptor(site.optionsMsg)
	if curMD == nil {
		return
	}

	nameSpan := entry.nameView.Node().Span()
	isFeatureRoot := !parts[0].GetIsExtension() && parts[0].GetNamePart() == "features"

	var debugName strings.Builder
	destPath := slices.Clone(site.optionsPath)
	var intermediates []protoreflect.FieldDescriptor
	var leafFD protoreflect.FieldDescriptor

	for i, part := range parts {
		rawPart := part.GetNamePart()
		if i > 0 {
			debugName.WriteByte('.')
		}
		var fd protoreflect.FieldDescriptor
		if part.GetIsExtension() {
			debugName.WriteByte('(')
			debugName.WriteString(rawPart)
			debugName.WriteByte(')')

			res := cs.syms.lookup(
				low.lf.Path,
				low.lf.RuntimeDeps,
				low.lf.OptionDeps,
				rawPart,
				site.relativeTo,
				LookupAll,
				true,
			)
			if res.Status == LookupShadowedAggregate {
				fullDbg := debugName.String()
				trimParen := strings.TrimPrefix(fullDbg, "(")
				cs.addError(low, nameSpan, CodeOptionUnknown, fmt.Sprintf(
					"Option %q is resolved to \"(%s)\", which is not defined. The innermost scope is searched first in name resolution. Consider using a leading '.'(i.e., \"(.%s\") to start from the outermost scope.",
					fullDbg, res.ResolvedName, trimParen,
				))
				return
			}
			if res.Status != LookupOK || res.Symbol == nil || (res.Symbol.Kind != SymbolExtension && res.Symbol.Kind != SymbolField) {
				cs.addError(low, nameSpan, CodeOptionUnknown, fmt.Sprintf(
					"Option %q unknown. Ensure that your proto definition file imports the proto which defines the option (i.e. via import option after edition 2024).",
					debugName.String(),
				))
				return
			}
			if isFeatureRoot && res.Symbol.File == low.lf.Path {
				cs.addError(low, nameSpan, CodeFeatureSameFile, fmt.Sprintf(
					"Feature %q can't be used in the same file it's defined in.",
					debugName.String(),
				))
				return
			}
			xd := cs.lookupExtensionDescriptor(res.Symbol.FullName)
			if xd == nil {
				cs.addError(low, nameSpan, CodeOptionUnknown, fmt.Sprintf(
					"Option %q unknown. Ensure that your proto definition file imports the proto which defines the option (i.e. via import option after edition 2024).",
					debugName.String(),
				))
				return
			}
			if xd.ContainingMessage() == nil || xd.ContainingMessage().FullName() != curMD.FullName() {
				cs.addError(low, nameSpan, CodeOptionType, fmt.Sprintf(
					"Option field %q is not a field or extension of message %q.",
					debugName.String(), curMD.Name(),
				))
				return
			}
			fd = xd
		} else {
			debugName.WriteString(rawPart)
			fd = curMD.Fields().ByName(protoreflect.Name(rawPart))
			if fd == nil {
				cs.addError(low, nameSpan, CodeOptionUnknown, fmt.Sprintf(
					"Option %q unknown. Ensure that your proto definition file imports the proto which defines the option (i.e. via import option after edition 2024).",
					debugName.String(),
				))
				return
			}
			if isFeatureRoot && fd.ParentFile() != nil && fd.ParentFile().Path() == low.lf.Path {
				cs.addError(low, nameSpan, CodeFeatureSameFile, fmt.Sprintf(
					"Feature %q can't be used in the same file it's defined in.",
					debugName.String(),
				))
				return
			}
		}

		destPath = append(destPath, int32(fd.Number()))
		if i < len(parts)-1 {
			if fd.Kind() != protoreflect.MessageKind && fd.Kind() != protoreflect.GroupKind {
				cs.addError(low, nameSpan, CodeOptionType, fmt.Sprintf(
					"Option %q is an atomic type, not a message.",
					debugName.String(),
				))
				return
			}
			if fd.Cardinality() == protoreflect.Repeated {
				cs.addError(low, nameSpan, CodeOptionType, fmt.Sprintf(
					"Option field %q is a repeated message. Repeated message options must be initialized using an aggregate value.",
					debugName.String(),
				))
				return
			}
			intermediates = append(intermediates, fd)
			curMD = fd.Message()
		} else {
			leafFD = fd
		}
	}

	if leafFD == nil {
		return
	}

	if leafFD.Cardinality() != protoreflect.Repeated {
		if seenWire.hasPath(intermediates, leafFD.Number()) {
			cs.addError(low, nameSpan, CodeOptionDuplicate, fmt.Sprintf(
				"Option %q was already set.",
				debugName.String(),
			))
			return
		}
	}

	leafWire, ok := cs.encodeOptionLeafValue(low, entry, leafFD)
	if !ok {
		return
	}

	// Wrap leafWire inside intermediate submessage/group tags from innermost to outermost.
	wrapped := leafWire
	for k := len(intermediates) - 1; k >= 0; k-- {
		inter := intermediates[k]
		var outer []byte
		if inter.Kind() == protoreflect.GroupKind {
			outer = protowire.AppendTag(outer, inter.Number(), protowire.StartGroupType)
			outer = append(outer, wrapped...)
			outer = protowire.AppendTag(outer, inter.Number(), protowire.EndGroupType)
		} else {
			outer = protowire.AppendTag(outer, inter.Number(), protowire.BytesType)
			outer = protowire.AppendBytes(outer, wrapped)
		}
		wrapped = outer
	}
	*accumWire = append(*accumWire, wrapped...)
	cs.recordWireOption(seenWire, intermediates, leafFD, leafWire)

	if !site.isMapEntry {
		srcPath := append(slices.Clone(site.optionsPath), pathUninterpretedOption, int32(entry.uninterpIndex))
		if leafFD.Cardinality() == protoreflect.Repeated {
			rk := descriptor.SourcePathKey(destPath)
			idx := repeatedCounts[rk]
			repeatedCounts[rk] = idx + 1
			destPath = append(destPath, idx)
		}
		low.interpretedPaths[descriptor.SourcePathKey(srcPath)] = destPath
	}
}

type wireFieldNode struct {
	children map[protowire.Number]*wireFieldNode
}

func (n *wireFieldNode) ensureChild(num protowire.Number) *wireFieldNode {
	if n.children == nil {
		n.children = make(map[protowire.Number]*wireFieldNode, 2)
	}
	ch := n.children[num]
	if ch == nil {
		ch = &wireFieldNode{}
		n.children[num] = ch
	}
	return ch
}

func (n *wireFieldNode) hasPath(intermediates []protoreflect.FieldDescriptor, leafNum protowire.Number) bool {
	cur := n
	for _, inter := range intermediates {
		if cur == nil || cur.children == nil {
			return false
		}
		cur = cur.children[inter.Number()]
	}
	if cur == nil || cur.children == nil {
		return false
	}
	_, ok := cur.children[leafNum]
	return ok
}

func (cs *compilerState) recordWireOption(
	root *wireFieldNode,
	intermediates []protoreflect.FieldDescriptor,
	leafFD protoreflect.FieldDescriptor,
	leafWire []byte,
) {
	cur := root
	for _, inter := range intermediates {
		cur = cur.ensureChild(inter.Number())
	}
	leafNode := cur.ensureChild(leafFD.Number())
	if leafFD.Kind() != protoreflect.MessageKind && leafFD.Kind() != protoreflect.GroupKind {
		return
	}
	if leafFD.Cardinality() == protoreflect.Repeated {
		return
	}
	num, wtyp, tagLen := protowire.ConsumeTag(leafWire)
	if tagLen < 0 || num != leafFD.Number() {
		return
	}
	var sub []byte
	switch {
	case leafFD.Kind() == protoreflect.MessageKind && wtyp == protowire.BytesType:
		var n int
		sub, n = protowire.ConsumeBytes(leafWire[tagLen:])
		if n < 0 {
			return
		}
	case leafFD.Kind() == protoreflect.GroupKind && wtyp == protowire.StartGroupType:
		var n int
		sub, n = protowire.ConsumeGroup(num, leafWire[tagLen:])
		if n < 0 {
			return
		}
	default:
		return
	}
	cs.recordMessageWireFields(leafNode, leafFD.Message(), sub, 0)
}

func (cs *compilerState) recordMessageWireFields(
	node *wireFieldNode,
	md protoreflect.MessageDescriptor,
	wire []byte,
	depth int,
) {
	if md == nil || depth > 128 {
		return
	}
	for len(wire) > 0 {
		num, wtyp, tagLen := protowire.ConsumeTag(wire)
		if tagLen < 0 {
			return
		}
		valLen := protowire.ConsumeFieldValue(num, wtyp, wire[tagLen:])
		if valLen < 0 {
			return
		}
		ch := node.ensureChild(num)
		fd := md.Fields().ByNumber(num)
		if fd == nil {
			if byNum := cs.extsDescByMsgNum[md.FullName()]; byNum != nil {
				fd = byNum[num]
			}
		}
		if fd != nil && fd.Cardinality() != protoreflect.Repeated {
			switch {
			case fd.Kind() == protoreflect.MessageKind && wtyp == protowire.BytesType:
				if sub, n := protowire.ConsumeBytes(wire[tagLen:]); n >= 0 {
					cs.recordMessageWireFields(ch, fd.Message(), sub, depth+1)
				}
			case fd.Kind() == protoreflect.GroupKind && wtyp == protowire.StartGroupType:
				if sub, n := protowire.ConsumeGroup(num, wire[tagLen:]); n >= 0 {
					cs.recordMessageWireFields(ch, fd.Message(), sub, depth+1)
				}
			}
		}
		wire = wire[tagLen+valLen:]
	}
}

func fieldEnforcesUTF8(fd protoreflect.FieldDescriptor) bool {
	if xtd, ok := fd.(protoreflect.ExtensionTypeDescriptor); ok {
		fd = xtd.Descriptor()
	}
	if ef, ok := fd.(interface{ EnforceUTF8() bool }); ok {
		return ef.EnforceUTF8()
	}
	return fd.Syntax() == protoreflect.Proto3
}

func (cs *compilerState) encodeOptionLeafValue(
	low *loweredFile,
	entry rawOptionEntry,
	fd protoreflect.FieldDescriptor,
) ([]byte, bool) {
	uo := entry.proto
	valSpan := entry.valueElem.Span()
	num := fd.Number()
	var out []byte

	switch fd.Kind() {
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		var v int32
		if uo.PositiveIntValue != nil {
			if uo.GetPositiveIntValue() > math.MaxInt32 {
				cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
					"Value out of range, %d to %d, for int32 option %q.",
					math.MinInt32, math.MaxInt32, fd.FullName(),
				))
				return nil, false
			}
			v = int32(uo.GetPositiveIntValue())
		} else if uo.NegativeIntValue != nil {
			if uo.GetNegativeIntValue() < math.MinInt32 {
				cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
					"Value out of range, %d to %d, for int32 option %q.",
					math.MinInt32, math.MaxInt32, fd.FullName(),
				))
				return nil, false
			}
			v = int32(uo.GetNegativeIntValue())
		} else {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be integer, from %d to %d, for int32 option %q.",
				math.MinInt32, math.MaxInt32, fd.FullName(),
			))
			return nil, false
		}
		switch fd.Kind() {
		case protoreflect.Int32Kind:
			out = protowire.AppendTag(out, num, protowire.VarintType)
			out = protowire.AppendVarint(out, uint64(int64(v)))
		case protoreflect.Sint32Kind:
			out = protowire.AppendTag(out, num, protowire.VarintType)
			out = protowire.AppendVarint(out, protowire.EncodeZigZag(int64(v)))
		case protoreflect.Sfixed32Kind:
			out = protowire.AppendTag(out, num, protowire.Fixed32Type)
			out = protowire.AppendFixed32(out, uint32(v))
		}
		return out, true

	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		var v int64
		if uo.PositiveIntValue != nil {
			if uo.GetPositiveIntValue() > math.MaxInt64 {
				cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
					"Value out of range, %d to %d, for int64 option %q.",
					int64(math.MinInt64), int64(math.MaxInt64), fd.FullName(),
				))
				return nil, false
			}
			v = int64(uo.GetPositiveIntValue())
		} else if uo.NegativeIntValue != nil {
			v = uo.GetNegativeIntValue()
		} else {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be integer, from %d to %d, for int64 option %q.",
				int64(math.MinInt64), int64(math.MaxInt64), fd.FullName(),
			))
			return nil, false
		}
		switch fd.Kind() {
		case protoreflect.Int64Kind:
			out = protowire.AppendTag(out, num, protowire.VarintType)
			out = protowire.AppendVarint(out, uint64(v))
		case protoreflect.Sint64Kind:
			out = protowire.AppendTag(out, num, protowire.VarintType)
			out = protowire.AppendVarint(out, protowire.EncodeZigZag(v))
		case protoreflect.Sfixed64Kind:
			out = protowire.AppendTag(out, num, protowire.Fixed64Type)
			out = protowire.AppendFixed64(out, uint64(v))
		}
		return out, true

	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		if uo.PositiveIntValue == nil {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be integer, from 0 to %d, for uint32 option %q.",
				uint32(math.MaxUint32), fd.FullName(),
			))
			return nil, false
		}
		if uo.GetPositiveIntValue() > math.MaxUint32 {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value out of range, 0 to %d, for uint32 option %q.",
				uint32(math.MaxUint32), fd.FullName(),
			))
			return nil, false
		}
		v := uint32(uo.GetPositiveIntValue())
		if fd.Kind() == protoreflect.Fixed32Kind {
			out = protowire.AppendTag(out, num, protowire.Fixed32Type)
			out = protowire.AppendFixed32(out, v)
		} else {
			out = protowire.AppendTag(out, num, protowire.VarintType)
			out = protowire.AppendVarint(out, uint64(v))
		}
		return out, true

	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		if uo.PositiveIntValue == nil {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be integer, from 0 to %d, for uint64 option %q.",
				uint64(math.MaxUint64), fd.FullName(),
			))
			return nil, false
		}
		v := uo.GetPositiveIntValue()
		if fd.Kind() == protoreflect.Fixed64Kind {
			out = protowire.AppendTag(out, num, protowire.Fixed64Type)
			out = protowire.AppendFixed64(out, v)
		} else {
			out = protowire.AppendTag(out, num, protowire.VarintType)
			out = protowire.AppendVarint(out, v)
		}
		return out, true

	case protoreflect.FloatKind:
		var v float32
		switch {
		case uo.DoubleValue != nil:
			v = float32(uo.GetDoubleValue())
		case uo.PositiveIntValue != nil:
			v = float32(uo.GetPositiveIntValue())
		case uo.NegativeIntValue != nil:
			v = float32(uo.GetNegativeIntValue())
		case uo.GetIdentifierValue() == "inf":
			v = float32(math.Inf(1))
		case uo.GetIdentifierValue() == "nan":
			v = float32(math.NaN())
		default:
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be number for float option %q.",
				fd.FullName(),
			))
			return nil, false
		}
		out = protowire.AppendTag(out, num, protowire.Fixed32Type)
		out = protowire.AppendFixed32(out, math.Float32bits(v))
		return out, true

	case protoreflect.DoubleKind:
		var v float64
		switch {
		case uo.DoubleValue != nil:
			v = uo.GetDoubleValue()
		case uo.PositiveIntValue != nil:
			v = float64(uo.GetPositiveIntValue())
		case uo.NegativeIntValue != nil:
			v = float64(uo.GetNegativeIntValue())
		case uo.GetIdentifierValue() == "inf":
			v = math.Inf(1)
		case uo.GetIdentifierValue() == "nan":
			v = math.NaN()
		default:
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be number for double option %q.",
				fd.FullName(),
			))
			return nil, false
		}
		out = protowire.AppendTag(out, num, protowire.Fixed64Type)
		out = protowire.AppendFixed64(out, math.Float64bits(v))
		return out, true

	case protoreflect.BoolKind:
		if uo.IdentifierValue == nil {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be identifier for boolean option %q.",
				fd.FullName(),
			))
			return nil, false
		}
		var bit uint64
		switch uo.GetIdentifierValue() {
		case "true":
			bit = 1
		case "false":
			bit = 0
		default:
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be \"true\" or \"false\" for boolean option %q.",
				fd.FullName(),
			))
			return nil, false
		}
		out = protowire.AppendTag(out, num, protowire.VarintType)
		out = protowire.AppendVarint(out, bit)
		return out, true

	case protoreflect.EnumKind:
		if uo.IdentifierValue == nil {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be identifier for enum-valued option %q.",
				fd.FullName(),
			))
			return nil, false
		}
		ed := fd.Enum()
		valName := uo.GetIdentifierValue()
		ev := ed.Values().ByName(protoreflect.Name(valName))
		if ev == nil {
			siblingFull := joinFullName(ed.FullName().Parent(), valName)
			if sibSym := cs.syms.lookupByFullNamePtr(siblingFull); sibSym != nil &&
				sibSym.Kind == SymbolEnumValue &&
				sibSym.EnumParent != ed.FullName() {
				cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
					"Enum type %q has no value named %q for option %q. This appears to be a value from a sibling type.",
					ed.FullName(), valName, fd.FullName(),
				))
				return nil, false
			}
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Enum type %q has no value named %q for option %q.",
				ed.FullName(), valName, fd.FullName(),
			))
			return nil, false
		}
		if evSym := cs.syms.lookupEnumValuePtr(ed.FullName(), valName); evSym != nil {
			if evSym.File == low.lf.Path || low.lf.RuntimeDeps[evSym.File] || low.lf.OptionDeps[evSym.File] {
				cs.syms.recordReference(low.lf.Path, evSym)
			}
		}
		out = protowire.AppendTag(out, num, protowire.VarintType)
		out = protowire.AppendVarint(out, uint64(int64(int32(ev.Number()))))
		return out, true

	case protoreflect.StringKind, protoreflect.BytesKind:
		if uo.StringValue == nil {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"Value must be quoted string for string option %q.",
				fd.FullName(),
			))
			return nil, false
		}
		if fd.Kind() == protoreflect.StringKind && fieldEnforcesUTF8(fd) && !utf8.Valid(uo.GetStringValue()) {
			cs.addError(low, valSpan, CodeOptionType, fmt.Sprintf(
				"String option %q contains invalid UTF-8.",
				fd.FullName(),
			))
			return nil, false
		}
		out = protowire.AppendTag(out, num, protowire.BytesType)
		out = protowire.AppendBytes(out, uo.GetStringValue())
		return out, true

	case protoreflect.MessageKind, protoreflect.GroupKind:
		subBytes, ok := cs.evaluateAggregateOption(low, entry, fd)
		if !ok {
			return nil, false
		}
		if fd.Kind() == protoreflect.GroupKind {
			out = protowire.AppendTag(out, num, protowire.StartGroupType)
			out = append(out, subBytes...)
			out = protowire.AppendTag(out, num, protowire.EndGroupType)
		} else {
			out = protowire.AppendTag(out, num, protowire.BytesType)
			out = protowire.AppendBytes(out, subBytes)
		}
		return out, true
	}

	return nil, false
}

func cloneFeatureSet(fs *descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
	if fs == nil {
		return nil
	}
	return proto.Clone(fs).(*descriptorpb.FeatureSet)
}

func (cs *compilerState) resolveFileFeatures(low *loweredFile, defaults *descriptorpb.FeatureSetDefaults) {
	featRes, err := edition.NewResolver(low.ed, defaults)
	if err != nil {
		// Unsupported edition was already reported during lowerOneFile; fall back
		// to Proto2 baseline so downstream checks never dereference nil FeatureSets.
		featRes, _ = edition.NewDefaultResolver(edition.Proto2)
	}

	mergeChecked := func(sp span.Span, parent, child *descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
		if low.ed < edition.Edition2023 && child != nil {
			cs.addError(low, sp, CodeFeatureInvalid, "Features are only valid under editions.")
			child = nil
		}
		if parent != nil && child == nil {
			return parent
		}
		merged, mErr := featRes.Merge(parent, child)
		if mErr != nil {
			cs.addError(low, sp, CodeFeatureInvalid, mErr.Error())
			merged, _ = featRes.Merge(parent, nil)
		}
		return merged
	}

	low.authoredFeatures = cloneFeatureSet(low.fdp.GetOptions().GetFeatures())
	low.resolvedFeatures = mergeChecked(low.ann.FileMeta.Span, nil, low.authoredFeatures)

	for _, le := range low.enums {
		cs.resolveEnumFeatures(low, le, low.resolvedFeatures, mergeChecked)
	}
	for _, lm := range low.messages {
		cs.resolveMessageFeatures(low, lm, low.resolvedFeatures, featRes, mergeChecked)
	}
	for _, ls := range low.services {
		ls.authoredFeatures = cloneFeatureSet(ls.proto.GetOptions().GetFeatures())
		ls.resolvedFeatures = mergeChecked(ls.nameSpan, low.resolvedFeatures, ls.authoredFeatures)
		for _, meth := range ls.methods {
			meth.authoredFeatures = cloneFeatureSet(meth.proto.GetOptions().GetFeatures())
			meth.resolvedFeatures = mergeChecked(meth.nameSpan, ls.resolvedFeatures, meth.authoredFeatures)
		}
	}
	// Extensions inherit from their LEXICAL parent (enclosing message if nested,
	// else declaring file — NEVER from the extendee message!).
	for _, lf := range low.extensions {
		extParent := low.resolvedFeatures
		if lf.containingMsg != nil && lf.containingMsg.resolvedFeatures != nil {
			extParent = lf.containingMsg.resolvedFeatures
		}
		lf.authoredFeatures = cloneFeatureSet(lf.proto.GetOptions().GetFeatures())
		if low.ed < edition.Edition2023 && lf.authoredFeatures != nil {
			if !lf.isMapEntryPart {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Features are only valid under editions.")
			}
			lf.authoredFeatures = nil
		}
		base := edition.SynthesizeFieldFeatures(low.ed, lf.proto, lf.authoredFeatures)
		if base == nil && extParent != nil {
			lf.resolvedFeatures = extParent
			continue
		}
		merged, mErr := featRes.Merge(extParent, base)
		if mErr != nil {
			cs.addError(low, lf.nameSpan, CodeFeatureInvalid, mErr.Error())
			merged, _ = featRes.Merge(extParent, nil)
		}
		lf.resolvedFeatures = merged
	}
}

func (cs *compilerState) resolveEnumFeatures(
	_ *loweredFile,
	le *loweredEnum,
	parentFeatures *descriptorpb.FeatureSet,
	mergeChecked func(span.Span, *descriptorpb.FeatureSet, *descriptorpb.FeatureSet) *descriptorpb.FeatureSet,
) {
	le.authoredFeatures = cloneFeatureSet(le.proto.GetOptions().GetFeatures())
	le.resolvedFeatures = mergeChecked(le.nameSpan, parentFeatures, le.authoredFeatures)
	for _, ev := range le.values {
		ev.authoredFeatures = cloneFeatureSet(ev.proto.GetOptions().GetFeatures())
		ev.resolvedFeatures = mergeChecked(ev.nameSpan, le.resolvedFeatures, ev.authoredFeatures)
	}
}

func (cs *compilerState) resolveMessageFeatures(
	low *loweredFile,
	lm *loweredMessage,
	parentFeatures *descriptorpb.FeatureSet,
	featRes *edition.Resolver,
	mergeChecked func(span.Span, *descriptorpb.FeatureSet, *descriptorpb.FeatureSet) *descriptorpb.FeatureSet,
) {
	lm.authoredFeatures = cloneFeatureSet(lm.proto.GetOptions().GetFeatures())
	lm.resolvedFeatures = mergeChecked(lm.nameSpan, parentFeatures, lm.authoredFeatures)

	// Oneofs MUST resolve BEFORE member fields!
	oneofs := lm.proto.GetOneofDecl()
	lm.oneofAuthored = make([]*descriptorpb.FeatureSet, len(oneofs))
	lm.oneofResolved = make([]*descriptorpb.FeatureSet, len(oneofs))
	for i, od := range oneofs {
		oSpan := lm.nameSpan
		if i < len(lm.oneofNameSpans) {
			oSpan = lm.oneofNameSpans[i]
		}
		lm.oneofAuthored[i] = cloneFeatureSet(od.GetOptions().GetFeatures())
		lm.oneofResolved[i] = mergeChecked(oSpan, lm.resolvedFeatures, lm.oneofAuthored[i])
	}

	for _, lxr := range lm.extRanges {
		lxr.authoredFeatures = cloneFeatureSet(lxr.proto.GetOptions().GetFeatures())
		lxr.resolvedFeatures = mergeChecked(lxr.span, lm.resolvedFeatures, lxr.authoredFeatures)
	}

	for _, lf := range lm.fields {
		fldParent := lm.resolvedFeatures
		if lf.proto.OneofIndex != nil {
			oidx := int(lf.proto.GetOneofIndex())
			if oidx >= 0 && oidx < len(lm.oneofResolved) && lm.oneofResolved[oidx] != nil {
				fldParent = lm.oneofResolved[oidx]
			}
		}
		lf.authoredFeatures = cloneFeatureSet(lf.proto.GetOptions().GetFeatures())
		if low.ed < edition.Edition2023 && lf.authoredFeatures != nil {
			if !lf.isMapEntryPart {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Features are only valid under editions.")
			}
			lf.authoredFeatures = nil
		}
		base := edition.SynthesizeFieldFeatures(low.ed, lf.proto, lf.authoredFeatures)
		if base == nil && fldParent != nil {
			lf.resolvedFeatures = fldParent
			continue
		}
		merged, mErr := featRes.Merge(fldParent, base)
		if mErr != nil {
			cs.addError(low, lf.nameSpan, CodeFeatureInvalid, mErr.Error())
			merged, _ = featRes.Merge(fldParent, nil)
		}
		lf.resolvedFeatures = merged
	}

	for _, ne := range lm.nestedEnums {
		cs.resolveEnumFeatures(low, ne, lm.resolvedFeatures, mergeChecked)
	}
	for _, nm := range lm.nestedMsgs {
		cs.resolveMessageFeatures(low, nm, lm.resolvedFeatures, featRes, mergeChecked)
	}
}

func cloneWithoutUninterpretedOptions(fdp *descriptorpb.FileDescriptorProto) *descriptorpb.FileDescriptorProto {
	cloned := proto.Clone(fdp).(*descriptorpb.FileDescriptorProto)
	clearAllUninterpretedOnFileProto(cloned)
	return cloned
}

func clearAllUninterpretedOnFileProto(fdp *descriptorpb.FileDescriptorProto) {
	if fdp == nil {
		return
	}
	if fdp.Options != nil {
		fdp.Options.UninterpretedOption = nil
	}
	clearEnumUninterp := func(enums []*descriptorpb.EnumDescriptorProto) {
		for _, edp := range enums {
			if edp.Options != nil {
				edp.Options.UninterpretedOption = nil
			}
			for _, v := range edp.GetValue() {
				if v.Options != nil {
					v.Options.UninterpretedOption = nil
				}
			}
		}
	}
	clearFieldUninterp := func(fields []*descriptorpb.FieldDescriptorProto) {
		for _, f := range fields {
			if f.Options != nil {
				f.Options.UninterpretedOption = nil
			}
		}
	}
	var clearMsgUninterp func(msgs []*descriptorpb.DescriptorProto)
	clearMsgUninterp = func(msgs []*descriptorpb.DescriptorProto) {
		for _, mdp := range msgs {
			if mdp.Options != nil {
				mdp.Options.UninterpretedOption = nil
			}
			clearFieldUninterp(mdp.GetField())
			clearFieldUninterp(mdp.GetExtension())
			clearEnumUninterp(mdp.GetEnumType())
			for _, od := range mdp.GetOneofDecl() {
				if od.Options != nil {
					od.Options.UninterpretedOption = nil
				}
			}
			for _, xr := range mdp.GetExtensionRange() {
				if xr.Options != nil {
					xr.Options.UninterpretedOption = nil
				}
			}
			clearMsgUninterp(mdp.GetNestedType())
		}
	}
	clearEnumUninterp(fdp.GetEnumType())
	clearMsgUninterp(fdp.GetMessageType())
	clearFieldUninterp(fdp.GetExtension())
	for _, sdp := range fdp.GetService() {
		if sdp.Options != nil {
			sdp.Options.UninterpretedOption = nil
		}
		for _, m := range sdp.GetMethod() {
			if m.Options != nil {
				m.Options.UninterpretedOption = nil
			}
		}
	}
}
