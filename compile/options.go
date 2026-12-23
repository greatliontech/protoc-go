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
	cs  *compilerState
	low *loweredFile
}

func (r schemaExtResolver) resolveExtension(
	lookupInCS func(*compilerState) protoreflect.ExtensionDescriptor,
	fallbackWKT func() (protoreflect.ExtensionType, error),
) (protoreflect.ExtensionType, error) {
	if r.cs != nil {
		if xd := lookupInCS(r.cs); xd != nil {
			if xt := r.cs.extTypesByFull[xd.FullName()]; xt != nil && descriptor.SameExtensionDescriptor(xt.TypeDescriptor(), xd) {
				return xt, nil
			}
			return descriptor.NewExtensionType(xd), nil
		}
		if r.low != nil && r.low.lf != nil {
			return nil, protoregistry.NotFound
		}
	}
	return fallbackWKT()
}

func (r schemaExtResolver) FindExtensionByName(field protoreflect.FullName) (protoreflect.ExtensionType, error) {
	return r.resolveExtension(
		func(cs *compilerState) protoreflect.ExtensionDescriptor {
			return cs.lookupExtensionDescriptorInClosure(r.low, field)
		},
		func() (protoreflect.ExtensionType, error) {
			return wkt.Types().FindExtensionByName(field)
		},
	)
}

func (r schemaExtResolver) FindExtensionByNumber(
	message protoreflect.FullName,
	field protoreflect.FieldNumber,
) (protoreflect.ExtensionType, error) {
	return r.resolveExtension(
		func(cs *compilerState) protoreflect.ExtensionDescriptor {
			return cs.lookupExtensionByNumberInClosure(r.low, message, field)
		},
		func() (protoreflect.ExtensionType, error) {
			return wkt.Types().FindExtensionByNumber(message, field)
		},
	)
}

func (cs *compilerState) extResolverForFile(low *loweredFile) protoregistry.ExtensionTypeResolver {
	return schemaExtResolver{cs: cs, low: low}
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

func (cs *compilerState) visibleClosurePaths(low *loweredFile, includeSelf bool) []string {
	if cs == nil || low == nil || low.lf == nil {
		return nil
	}
	seen := make(map[string]bool, len(low.lf.RuntimeDeps)+len(low.lf.OptionDeps)+1)
	out := make([]string, 0, len(low.lf.RuntimeDeps)+len(low.lf.OptionDeps)+1)
	seen[low.lf.Path] = true
	if includeSelf {
		out = append(out, low.lf.Path)
	}
	fb := cs.buildFallbackResolver()
	var visitVisible func(p string)
	visitVisible = func(p string) {
		if p == "" || seen[p] {
			return
		}
		if depLow := cs.filesByPath[p]; depLow != nil && depLow.lf != nil {
			seen[p] = true
			out = append(out, p)
			for _, pub := range depLow.lf.publicDependencies() {
				visitVisible(pub)
			}
			return
		}
		if fb != nil {
			if fd, err := fb.FindFileByPath(p); err == nil && fd != nil && !fd.IsPlaceholder() {
				seen[p] = true
				out = append(out, p)
				for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
					imp := imps.Get(i)
					if imp.IsPublic {
						visitVisible(imp.Path())
					}
				}
			}
		}
	}
	for _, dep := range low.lf.Dependencies {
		visitVisible(dep)
	}
	for _, odep := range low.lf.OptionDependencies {
		visitVisible(odep)
	}
	return out
}

func (cs *compilerState) closureFileDescriptor(p string, descSet *descriptor.Set) protoreflect.FileDescriptor {
	if p == "" || cs == nil {
		return nil
	}
	if descSet != nil {
		if df, ok := descSet.FileByPath(p); ok && df != nil && !df.IsPlaceholder() {
			return df
		}
	}
	if df := cs.builtFiles[p]; df != nil && !df.IsPlaceholder() {
		return df
	}
	if fb := cs.buildFallbackResolver(); fb != nil {
		if fd, err := fb.FindFileByPath(p); err == nil && fd != nil && !fd.IsPlaceholder() {
			return fd
		}
	}
	return nil
}

func (cs *compilerState) snapshotExtResolverForFile(low *loweredFile, descSet *descriptor.Set) protoregistry.ExtensionTypeResolver {
	if cs == nil || low == nil || low.lf == nil {
		return wkt.Types()
	}
	paths := cs.visibleClosurePaths(low, true)
	var byName map[protoreflect.FullName]protoreflect.ExtensionType
	var byMsgNum map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionType
	indexExt := func(xd protoreflect.ExtensionDescriptor) bool {
		if xd == nil {
			return true
		}
		if byName == nil {
			byName = make(map[protoreflect.FullName]protoreflect.ExtensionType)
			byMsgNum = make(map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionType)
		}
		xt := descriptor.NewExtensionType(xd)
		if _, exists := byName[xd.FullName()]; !exists {
			byName[xd.FullName()] = xt
		}
		if extendee := xd.ContainingMessage(); extendee != nil {
			m := byMsgNum[extendee.FullName()]
			if m == nil {
				m = make(map[protoreflect.FieldNumber]protoreflect.ExtensionType)
				byMsgNum[extendee.FullName()] = m
			}
			if _, exists := m[xd.Number()]; !exists {
				m[xd.Number()] = xt
			}
		}
		return true
	}
	for _, p := range paths {
		descriptor.ForEachExtensionInFile(cs.closureFileDescriptor(p, descSet), indexExt)
	}
	if len(byName) == 0 {
		return wkt.Types()
	}
	return &snapshotExtResolver{
		byName:   byName,
		byMsgNum: byMsgNum,
	}
}

func hasSiblingEnumValueOnParent(ed protoreflect.EnumDescriptor, valName protoreflect.Name) bool {
	if ed == nil || ed.Parent() == nil {
		return false
	}
	var enums protoreflect.EnumDescriptors
	switch p := ed.Parent().(type) {
	case protoreflect.FileDescriptor:
		enums = p.Enums()
	case protoreflect.MessageDescriptor:
		enums = p.Enums()
	}
	if enums == nil {
		return false
	}
	for i := range enums.Len() {
		sib := enums.Get(i)
		if sib.FullName() != ed.FullName() && sib.Values().ByName(valName) != nil {
			return true
		}
	}
	return false
}

func (cs *compilerState) lookupMessageDescriptor(fn protoreflect.FullName) protoreflect.MessageDescriptor {
	return cs.lookupMessageDescriptorInFile("", fn)
}

func (cs *compilerState) lookupMessageDescriptorInFile(file string, fn protoreflect.FullName) protoreflect.MessageDescriptor {
	if file != "" {
		if fd := cs.closureFileDescriptor(file, nil); fd != nil {
			return descriptor.FindMessageInFile(fd, fn)
		}
		return nil
	}
	if md := cs.msgsDescByFull[fn]; md != nil {
		return md
	}
	return lookupCanonicalWKTMessageDescriptor(fn)
}

func lookupCanonicalWKTMessageDescriptor(fn protoreflect.FullName) protoreflect.MessageDescriptor {
	if strings.HasPrefix(string(fn), "google.protobuf.") {
		if descFile, ok := wkt.Lookup("google/protobuf/descriptor.proto"); ok {
			if md := descriptor.FindMessageInFile(descFile, fn); md != nil {
				return md
			}
		}
		if anyFile, ok := wkt.Lookup("google/protobuf/any.proto"); ok && fn == descriptor.AnyFullName {
			if md := descriptor.FindMessageInFile(anyFile, fn); md != nil {
				return md
			}
		}
	}
	return nil
}

func (cs *compilerState) lookupOptionsMessageDescriptorForFile(low *loweredFile, optsMsg proto.Message) protoreflect.MessageDescriptor {
	if optsMsg == nil {
		return nil
	}
	fn := optsMsg.ProtoReflect().Descriptor().FullName()
	if low != nil && low.lf != nil {
		for _, p := range cs.visibleClosurePaths(low, true) {
			if fd := cs.closureFileDescriptor(p, nil); fd != nil {
				if md := descriptor.FindMessageInFile(fd, fn); md != nil {
					return md
				}
			}
		}
		return lookupCanonicalWKTMessageDescriptor(fn)
	}
	return cs.lookupMessageDescriptor(fn)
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

func (cs *compilerState) resolveParenthesizedOptionField(
	low *loweredFile,
	curMD protoreflect.MessageDescriptor,
	sym *Symbol,
) (protoreflect.FieldDescriptor, *Symbol) {
	lookupCandidate := func(s *Symbol) protoreflect.FieldDescriptor {
		if s == nil {
			return nil
		}
		switch s.Kind {
		case SymbolExtension:
			if xd := cs.lookupExtensionDescriptorInFile(s.File, s.FullName); xd != nil {
				return xd
			}
		case SymbolField:
			if parentMD := cs.lookupMessageDescriptorInFile(s.File, s.Parent); parentMD != nil {
				return parentMD.Fields().ByName(s.FullName.Name())
			}
		}
		return nil
	}

	fd := lookupCandidate(sym)
	if !cs.cfg.resilient {
		return fd, sym
	}
	if fd != nil && fd.ContainingMessage() != nil && fd.ContainingMessage().FullName() == curMD.FullName() {
		return fd, sym
	}
	isVis := func(s *Symbol) bool {
		return s != nil && (s.Kind == SymbolExtension || s.Kind == SymbolField) &&
			(s.File == low.lf.Path || low.lf.RuntimeDeps[s.File] || low.lf.OptionDeps[s.File])
	}
	var firstAny protoreflect.FieldDescriptor
	var firstAnySym *Symbol
	if fd != nil {
		firstAny = fd
		firstAnySym = sym
	}
	for _, alt := range cs.syms.allByFull[sym.FullName] {
		if !isVis(alt) {
			continue
		}
		cand := lookupCandidate(alt)
		if cand == nil {
			continue
		}
		if cand.ContainingMessage() != nil && cand.ContainingMessage().FullName() == curMD.FullName() {
			return cand, alt
		}
		if firstAny == nil {
			firstAny = cand
			firstAnySym = alt
		}
	}
	return firstAny, firstAnySym
}

func (cs *compilerState) lookupExtensionDescriptorInFile(file string, fn protoreflect.FullName) protoreflect.ExtensionDescriptor {
	if file != "" {
		if fd := cs.closureFileDescriptor(file, nil); fd != nil {
			return descriptor.FindExtensionInFile(fd, fn)
		}
		return nil
	}
	return cs.lookupExtensionDescriptor(fn)
}

func (cs *compilerState) isWKTShadowedInClosure(low *loweredFile, wktPath string) bool {
	if low == nil || low.lf == nil || wktPath == "" {
		return false
	}
	for _, p := range cs.visibleClosurePaths(low, true) {
		if p == wktPath {
			if depLow := cs.filesByPath[p]; depLow != nil && !depLow.isCanonicalWKT() {
				return true
			}
		}
	}
	return false
}

func (cs *compilerState) lookupExtensionInClosure(
	low *loweredFile,
	findInFile func(protoreflect.FileDescriptor) protoreflect.ExtensionDescriptor,
	findWKT func() (protoreflect.ExtensionType, error),
	fallback func() protoreflect.ExtensionDescriptor,
) protoreflect.ExtensionDescriptor {
	if low != nil && low.lf != nil {
		for _, p := range cs.visibleClosurePaths(low, true) {
			if fd := cs.closureFileDescriptor(p, nil); fd != nil {
				if xd := findInFile(fd); xd != nil {
					return xd
				}
			}
		}
		if xt, err := findWKT(); err == nil {
			if xd := xt.TypeDescriptor(); !cs.isWKTShadowedInClosure(low, xd.ParentFile().Path()) {
				return xd
			}
		}
		return nil
	}
	return fallback()
}

func (cs *compilerState) lookupExtensionDescriptorInClosure(low *loweredFile, fn protoreflect.FullName) protoreflect.ExtensionDescriptor {
	return cs.lookupExtensionInClosure(
		low,
		func(fd protoreflect.FileDescriptor) protoreflect.ExtensionDescriptor {
			return descriptor.FindExtensionInFile(fd, fn)
		},
		func() (protoreflect.ExtensionType, error) {
			return wkt.Types().FindExtensionByName(fn)
		},
		func() protoreflect.ExtensionDescriptor {
			return cs.lookupExtensionDescriptor(fn)
		},
	)
}

func (cs *compilerState) lookupExtensionByNumberInClosure(
	low *loweredFile,
	message protoreflect.FullName,
	num protoreflect.FieldNumber,
) protoreflect.ExtensionDescriptor {
	return cs.lookupExtensionInClosure(
		low,
		func(fd protoreflect.FileDescriptor) protoreflect.ExtensionDescriptor {
			return descriptor.FindExtensionByNumberInFile(fd, message, num)
		},
		func() (protoreflect.ExtensionType, error) {
			return wkt.Types().FindExtensionByNumber(message, num)
		},
		func() protoreflect.ExtensionDescriptor {
			return cs.extsDescByMsgNum[message][num]
		},
	)
}

func (cs *compilerState) lookupEnumDescriptorInFile(file string, fn protoreflect.FullName) protoreflect.EnumDescriptor {
	if file != "" {
		if fd := cs.closureFileDescriptor(file, nil); fd != nil {
			return descriptor.FindEnumInFile(fd, fn)
		}
		return nil
	}
	return cs.enumsDescByFull[fn]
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
	descriptor.ForEachEnumInFile(df, func(ed protoreflect.EnumDescriptor) bool {
		indexEnum(ed)
		return true
	})
	descriptor.ForEachExtensionInFile(df, func(xd protoreflect.ExtensionDescriptor) bool {
		indexExt(xd)
		return true
	})
	descriptor.ForEachMessageInFile(df, func(md protoreflect.MessageDescriptor) bool {
		cs.msgsDescByFull[md.FullName()] = md
		return true
	})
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
	compiledDefaults := cs.featureDefaultsForFile(low)
	needPrePass1Stage, hasRootParen := lowOptionStagePresence(low)
	clearAllUninterpretedOnFileProto(low.fdp)

	withStageFile := func(fn func()) {
		stageProto := cloneWithoutUninterpretedOptions(low.fdp)
		if stageDF, _ := cs.buildOneDescriptorFile(low, stageProto, compiledDefaults); stageDF != nil {
			cs.indexBuiltFileDescriptors(stageDF)
			prevBuilt, hadPrevBuilt := cs.builtFiles[low.lf.Path]
			cs.builtFiles[low.lf.Path] = stageDF
			fn()
			if hadPrevBuilt {
				cs.builtFiles[low.lf.Path] = prevBuilt
			} else {
				delete(cs.builtFiles, low.lf.Path)
			}
			return
		}
		fn()
	}

	// 1. Pass 1: Interpret unparenthesized-root options (`!name[0].is_extension`),
	// including `features.*`, `features.(pkg.custom_feat).*`, and `features = { ... }`.
	// Mount a pre-Pass-1 stage descriptor whenever any non-root segment is
	// parenthesized or an aggregate literal is present so same-file symbols resolve.
	if needPrePass1Stage {
		withStageFile(func() {
			cs.interpretFileOptionsPass(low, false, repeatedCounts)
		})
	} else {
		cs.interpretFileOptionsPass(low, false, repeatedCounts)
	}
	adjustMessageSetMaxRanges(low)

	// 2. Resolve all FeatureSets in pre-order from `low`'s transitive import closure.
	cs.resolveFileFeatures(low, compiledDefaults)

	// 3. Pass 2: Build a fresh Stage-1 protoreflect schema from Pass-1-populated
	// `low.fdp` (preserving `targets`, `retention`, and `features` set in Pass 1)
	// and interpret parenthesized-root options (`name[0].is_extension`) with a
	// per-pass duplicate tracker. Whenever Pass 1 populated `options.features != nil`
	// on a site, restore that Pass-1 `FeatureSet` snapshot after recording any
	// Pass-2-modified `FeatureSet` for post-option edition lifetime validation.
	if hasRootParen {
		pass1Feats := snapshotOptionSiteFeatures(low.optionSites)
		withStageFile(func() {
			cs.interpretFileOptionsPass(low, true, repeatedCounts)
		})
		restorePass1OptionSiteFeatures(low, pass1Feats)
	}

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
		cs.builtFiles[low.lf.Path] = finalDF
		if err := cs.schemaProtoReg.RegisterFile(finalDF); err == nil {
			low.builtExact = exact
		}
		cs.registerFileCustomFeatureExtensions(low)
	}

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

func adjustMessageSetMaxRanges(low *loweredFile) {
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
}

func lowOptionStagePresence(low *loweredFile) (needPrePass1Stage bool, hasRoot bool) {
	for _, site := range low.optionSites {
		if site == nil {
			continue
		}
		for _, entry := range site.entries {
			parts := entry.proto.GetName()
			if len(parts) == 0 {
				continue
			}
			if parts[0].GetIsExtension() {
				hasRoot = true
			} else {
				if entry.hasMsgLiteral || entry.proto.AggregateValue != nil {
					needPrePass1Stage = true
				}
				for _, p := range parts[1:] {
					if p.GetIsExtension() {
						needPrePass1Stage = true
						break
					}
				}
			}
			if needPrePass1Stage && hasRoot {
				return true, true
			}
		}
	}
	return needPrePass1Stage, hasRoot
}

func (cs *compilerState) featureDefaultsForFile(low *loweredFile) *descriptorpb.FeatureSetDefaults {
	if cs == nil || low == nil || len(cs.customFeatureExtsByFile) == 0 {
		return nil
	}
	var exts []protoreflect.ExtensionDescriptor
	for _, p := range cs.visibleClosurePaths(low, false) {
		exts = append(exts, cs.customFeatureExtsByFile[p]...)
	}
	return descriptor.CompileCustomFeatureDefaults(exts)
}

func (cs *compilerState) registerFileCustomFeatureExtensions(low *loweredFile) {
	var fileExts []protoreflect.ExtensionDescriptor
	descriptor.CollectCustomFeatureExtensions(cs.builtFiles[low.lf.Path], &fileExts)
	if len(fileExts) > 0 {
		cs.customFeatureExtsByFile[low.lf.Path] = fileExts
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

func (cs *compilerState) buildPhase2FallbackResolver() descriptor.FallbackResolver {
	base := cs.buildFallbackResolver()
	return descriptor.FallbackFunc(func(p string) (protoreflect.FileDescriptor, error) {
		if df, ok := cs.builtFiles[p]; ok && df != nil {
			return df, nil
		}
		if base != nil {
			return base.FindFileByPath(p)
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
			FeatureDefaults: cs.featureDefaultsForFile(low),
			AllowUnstable:   cs.cfg.allowUnstable,
			Fallback:        cs.buildPhase2FallbackResolver(),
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
		if err := cs.schemaProtoReg.RegisterFile(df); err != nil {
			low.builtExact = false
		}
		cs.indexBuiltFileDescriptors(df)
		cs.builtFiles[low.lf.Path] = df
		cs.registerFileCustomFeatureExtensions(low)
	}
}

func (cs *compilerState) buildOneDescriptorFile(
	low *loweredFile,
	fdp *descriptorpb.FileDescriptorProto,
	defaults *descriptorpb.FeatureSetDefaults,
) (*descriptor.File, bool) {
	baseFallback := cs.buildFallbackResolver()
	bopts := descriptor.BuildOptions{
		FeatureDefaults: defaults,
		AllowUnstable:   cs.cfg.allowUnstable,
		Fallback:        cs.buildPhase2FallbackResolver(),
	}

	canTryExact := !low.hadError || low.isImmutableTier()
	if canTryExact {
		for _, dep := range fdp.GetDependency() {
			if _, ok := cs.builtFiles[dep]; !ok {
				if _, fbOK := lookupFallbackFile(baseFallback, dep); !fbOK {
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
	sanitized, sanitizedAnn := sanitizePartialFileProto(fdp, low.ann, cs.builtFiles, bopts, nil, nil, cs.syms)
	df, err := descriptor.BuildFile(sanitized, cs.schemaProtoReg, bopts, sanitizedAnn)
	if err != nil {
		return nil, false
	}
	return df, false
}

type hasFeaturesOption interface {
	GetFeatures() *descriptorpb.FeatureSet
}

func optionSiteFeatures(site *optionSite) *descriptorpb.FeatureSet {
	if site == nil || site.optionsMsg == nil {
		return nil
	}
	if hf, ok := site.optionsMsg.(hasFeaturesOption); ok {
		return hf.GetFeatures()
	}
	return nil
}

func setOptionSiteFeatures(site *optionSite, fs *descriptorpb.FeatureSet) {
	if site == nil || site.optionsMsg == nil {
		return
	}
	cloned := cloneFeatureSet(fs)
	switch m := site.optionsMsg.(type) {
	case *descriptorpb.FileOptions:
		m.Features = cloned
	case *descriptorpb.MessageOptions:
		m.Features = cloned
	case *descriptorpb.FieldOptions:
		m.Features = cloned
	case *descriptorpb.OneofOptions:
		m.Features = cloned
	case *descriptorpb.ExtensionRangeOptions:
		m.Features = cloned
	case *descriptorpb.EnumOptions:
		m.Features = cloned
	case *descriptorpb.EnumValueOptions:
		m.Features = cloned
	case *descriptorpb.ServiceOptions:
		m.Features = cloned
	case *descriptorpb.MethodOptions:
		m.Features = cloned
	}
}

func snapshotOptionSiteFeatures(sites []*optionSite) []*descriptorpb.FeatureSet {
	out := make([]*descriptorpb.FeatureSet, len(sites))
	for i, site := range sites {
		out[i] = cloneFeatureSet(optionSiteFeatures(site))
	}
	return out
}

func restorePass1OptionSiteFeatures(low *loweredFile, pass1Feats []*descriptorpb.FeatureSet) {
	for i, site := range low.optionSites {
		if site == nil {
			continue
		}
		if i >= len(pass1Feats) || pass1Feats[i] == nil {
			if optionSiteFeatures(site) != nil && !site.isMapEntry {
				low.ann.RecordPass2OnlyFeaturesPath(site.optionsPath)
			}
			continue
		}
		cur := optionSiteFeatures(site)
		if !proto.Equal(pass1Feats[i], cur) {
			if low.pass2OverwrittenFeatures == nil {
				low.pass2OverwrittenFeatures = make(map[*optionSite]*descriptorpb.FeatureSet)
			}
			low.pass2OverwrittenFeatures[site] = cloneFeatureSet(cur)
		}
		setOptionSiteFeatures(site, pass1Feats[i])
	}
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
	curMD := cs.lookupOptionsMessageDescriptorForFile(low, site.optionsMsg)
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

			res := cs.syms.Resolve(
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
			var symToRecord *Symbol
			if res.Status == LookupOK && res.Symbol != nil {
				fd, symToRecord = cs.resolveParenthesizedOptionField(low, curMD, res.Symbol)
			}
			if fd == nil {
				cs.addError(low, nameSpan, CodeOptionUnknown, fmt.Sprintf(
					"Option %q unknown. Ensure that your proto definition file imports the proto which defines the option (i.e. via import option after edition 2024).",
					debugName.String(),
				))
				return
			}
			cs.syms.recordReference(low.lf.Path, symToRecord)
			if !fd.IsExtension() && fd.ContainingMessage() != nil {
				cs.syms.recordSymbolOnly(low.lf.Path, fd.ContainingMessage().FullName())
			}
			if fd.ContainingMessage() == nil || fd.ContainingMessage().FullName() != curMD.FullName() {
				cs.addError(low, nameSpan, CodeOptionType, fmt.Sprintf(
					"Option field %q is not a field or extension of message %q.",
					debugName.String(), curMD.Name(),
				))
				return
			}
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
			cs.syms.recordSymbolOnly(low.lf.Path, fd.FullName())
		}

		if isFeatureRoot && fd.IsExtension() && curMD.FullName() == "google.protobuf.FeatureSet" &&
			fd.ParentFile() != nil && fd.ParentFile().Path() == low.lf.Path {
			cs.addError(low, nameSpan, CodeFeatureSameFile, fmt.Sprintf(
				"Feature %q can't be used in the same file it's defined in.",
				debugName.String(),
			))
			return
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
	cs.recordWireOption(low, seenWire, intermediates, leafFD, leafWire)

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
	low *loweredFile,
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
	cs.recordMessageWireFields(low, leafNode, leafFD.Message(), sub, 0)
}

func (cs *compilerState) recordMessageWireFields(
	low *loweredFile,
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
			fd = cs.lookupExtensionByNumberInClosure(low, md.FullName(), num)
		}
		if fd != nil && fd.Cardinality() != protoreflect.Repeated {
			switch {
			case fd.Kind() == protoreflect.MessageKind && wtyp == protowire.BytesType:
				if sub, n := protowire.ConsumeBytes(wire[tagLen:]); n >= 0 {
					cs.recordMessageWireFields(low, ch, fd.Message(), sub, depth+1)
				}
			case fd.Kind() == protoreflect.GroupKind && wtyp == protowire.StartGroupType:
				if sub, n := protowire.ConsumeGroup(num, wire[tagLen:]); n >= 0 {
					cs.recordMessageWireFields(low, ch, fd.Message(), sub, depth+1)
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
			var edFile string
			if ed.ParentFile() != nil {
				edFile = ed.ParentFile().Path()
			}
			siblingFull := descriptor.JoinFullName(ed.FullName().Parent(), valName)
			if hasSiblingEnumValueOnParent(ed, protoreflect.Name(valName)) ||
				cs.syms.hasVisibleSiblingEnumValue(low.lf.Path, edFile, low.lf.RuntimeDeps, low.lf.OptionDeps, siblingFull, ed.FullName()) {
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
		var edFile string
		if ed.ParentFile() != nil {
			edFile = ed.ParentFile().Path()
		}
		if evSym := cs.syms.lookupEnumValueInFilePtr(edFile, ed.FullName(), valName); evSym != nil &&
			(evSym.File == low.lf.Path || low.lf.RuntimeDeps[evSym.File] || low.lf.OptionDeps[evSym.File]) {
			cs.syms.recordReference(low.lf.Path, evSym)
		} else {
			cs.syms.recordSymbolOnly(low.lf.Path, ev.FullName())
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

func effectiveFeatureEdition(ed edition.Edition, allowUnstable bool) (edition.Edition, bool) {
	if ed != edition.Unknown && edition.CheckSupported(ed, edition.AdmissionOptions{AllowUnstable: allowUnstable}) == nil {
		return ed, true
	}
	if ed.IsEditions() {
		return edition.Maximum, false
	}
	return edition.Proto2, false
}

func (cs *compilerState) resolveFileFeatures(low *loweredFile, defaults *descriptorpb.FeatureSetDefaults) {
	effEd, _ := effectiveFeatureEdition(low.ed, cs.cfg.allowUnstable)
	featRes, err := edition.NewResolver(effEd, defaults)
	if err != nil {
		// Unsupported edition was already reported during lowerOneFile; fall back
		// to the clamped feature baseline so downstream checks and partial
		// sanitization evaluate against the identical FeatureSet defaults.
		featRes, _ = edition.NewDefaultResolver(effEd)
	}

	mergeChecked := func(sp span.Span, parent, child *descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
		if !low.ed.IsEditions() && child != nil {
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
		cs.resolveMessageFeatures(low, effEd, lm, low.resolvedFeatures, featRes, mergeChecked)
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
		if !low.ed.IsEditions() && lf.authoredFeatures != nil {
			if !lf.isMapEntryPart {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Features are only valid under editions.")
			}
			lf.authoredFeatures = nil
		}
		base := edition.SynthesizeFieldFeatures(effEd, lf.proto, lf.authoredFeatures)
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
	effEd edition.Edition,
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
		if !low.ed.IsEditions() && lf.authoredFeatures != nil {
			if !lf.isMapEntryPart {
				cs.addError(low, lf.nameSpan, CodeFeatureInvalid, "Features are only valid under editions.")
			}
			lf.authoredFeatures = nil
		}
		base := edition.SynthesizeFieldFeatures(effEd, lf.proto, lf.authoredFeatures)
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
		cs.resolveMessageFeatures(low, effEd, nm, lm.resolvedFeatures, featRes, mergeChecked)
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
