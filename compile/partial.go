// Canonical WKT and prebuilt descriptor adoption plus tiered partial-mode
// sanitization and SourceCodeInfo path remapping for resilient compilation.

package compile

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

type wktExtNumEntry struct {
	extendee protoreflect.FullName
	num      int32
	sym      *Symbol
	tagSpan  span.Span
}

type canonicalWKTFileEntry struct {
	low     *loweredFile
	bodyFDP *descriptorpb.FileDescriptorProto
	sci     *descriptorpb.SourceCodeInfo
	df      *descriptor.File
	symbols []*Symbol
	extNums []wktExtNumEntry
}

type canonicalWKTBundle struct {
	byPath map[string]*canonicalWKTFileEntry
}

var (
	getCanonicalWKTWithSCI = sync.OnceValue(func() *canonicalWKTBundle {
		return buildCanonicalWKTBundle(true)
	})
	getCanonicalWKTNoSCI = sync.OnceValue(func() *canonicalWKTBundle {
		return buildCanonicalWKTBundle(false)
	})
)

func buildCanonicalWKTBundle(includeSCI bool) *canonicalWKTBundle {
	paths := wkt.Paths()
	canonParsed := getCanonicalWKTParsed()
	trees := make(map[string]*syntax.Tree, len(paths))
	summaries := make(map[string]*FileSummary, len(paths))
	for p, cw := range canonParsed {
		trees[p] = cw.tree
		summaries[p] = cw.summary
	}
	closure, loadDiags := loadClosure(paths, wkt.Resolver(), closureOptions{
		Trees:     trees,
		Summaries: summaries,
	})
	cs := newCompilerState(closure, lowerConfig{
		includeSourceInfo: includeSCI,
	}, loadDiags)
	cs.lowerAllBootstrap()
	cs.evaluateOptionsAndValidateAll()
	if errs := cs.bag.Sorted(); len(errs) > 0 {
		panic(fmt.Sprintf("compile: canonical WKT bootstrap produced diagnostics: %v", errs))
	}

	byPath := make(map[string]*canonicalWKTFileEntry, len(paths))
	for _, low := range cs.filesOrder {
		df := cs.builtFiles[low.lf.Path]
		if df == nil {
			panic(fmt.Sprintf("compile: canonical WKT bootstrap missing descriptor for %s", low.lf.Path))
		}
		var bodyFDP *descriptorpb.FileDescriptorProto
		var sci *descriptorpb.SourceCodeInfo
		if low.fdp != nil {
			sci = low.fdp.SourceCodeInfo
			bodyFDP = proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto)
			bodyFDP.SourceCodeInfo = nil
		}
		entry := &canonicalWKTFileEntry{
			low:     low,
			bodyFDP: bodyFDP,
			sci:     sci,
			df:      df,
		}
		for _, lf := range low.extensions {
			num := lf.proto.GetNumber()
			if lf.hasValidTag && num > 0 && lf.extendeeMsg != nil {
				if extSym := cs.syms.lookupInFilePtr(low.lf.Path, lf.fullName); extSym != nil {
					entry.extNums = append(entry.extNums, wktExtNumEntry{
						extendee: lf.extendeeMsg.fullName,
						num:      num,
						sym:      extSym,
						tagSpan:  lf.tagSpan,
					})
				}
			}
		}
		byPath[low.lf.Path] = entry
	}
	for _, sym := range cs.syms.regOrder {
		if entry := byPath[sym.File]; entry != nil {
			entry.symbols = append(entry.symbols, sym)
		}
	}
	return &canonicalWKTBundle{byPath: byPath}
}

func (cs *compilerState) canonicalWKTBundle() *canonicalWKTBundle {
	if cs.cfg.includeSourceInfo {
		return getCanonicalWKTWithSCI()
	}
	return getCanonicalWKTNoSCI()
}

func (cs *compilerState) adoptCanonicalWKTFile(lf *loadedFile) *loweredFile {
	entry := cs.canonicalWKTBundle().byPath[lf.Path]
	if entry == nil {
		return cs.lowerOneFile(lf)
	}
	wktLow := entry.low
	if wktLow.pkg != "" {
		cs.syms.registerPackage(lf.Path, string(wktLow.pkg), wktLow.pkgSpan, cs.bag)
	}
	for _, sym := range entry.symbols {
		cs.syms.register(sym, cs.bag)
	}
	for _, lm := range wktLow.allMessages {
		cs.recordLoweredMessage(lf.Path, lm.fullName, lm, true)
	}
	for _, le := range wktLow.allEnums {
		cs.recordLoweredEnum(lf.Path, le.fullName, le, true)
	}
	cs.indexBuiltFileDescriptors(entry.df)
	_ = cs.schemaProtoReg.RegisterFile(entry.df)
	cs.builtFiles[lf.Path] = entry.df

	annCopy := wktLow.ann.Clone()
	return &loweredFile{
		lf:               lf,
		ed:               wktLow.ed,
		pkg:              wktLow.pkg,
		pkgSpan:          wktLow.pkgSpan,
		fdp:              wktLow.fdp,
		ann:              annCopy,
		enums:            wktLow.enums,
		messages:         wktLow.messages,
		allMessages:      wktLow.allMessages,
		allEnums:         wktLow.allEnums,
		allFields:        wktLow.allFields,
		extensions:       wktLow.extensions,
		services:         wktLow.services,
		resolvedFeatures: wktLow.resolvedFeatures,
		fromCanonicalWKT: true,
		builtExact:       true,
		wktExtNums:       entry.extNums,
	}
}

func (cs *compilerState) adoptPrebuiltDescriptorFile(lf *loadedFile) *loweredFile {
	df := lf.Prebuilt
	fdp := df.ToSourceProto()
	hadSCI := fdp != nil && fdp.SourceCodeInfo != nil
	if !cs.cfg.includeSourceInfo && fdp != nil {
		fdp.SourceCodeInfo = nil
	}

	low := &loweredFile{
		lf:               lf,
		ed:               df.EditionValue(),
		pkg:              df.Package(),
		fdp:              fdp,
		ann:              &descriptor.SourceAnnotations{ReferencedSymbols: df.ReferencedSymbols()},
		resolvedFeatures: df.ResolvedFeatures(),
		fromCanonicalWKT: true,
		prebuiltHadSCI:   hadSCI,
	}
	for _, p := range df.Pass2OnlyFeaturesPaths() {
		low.ann.RecordPass2OnlyFeaturesPath(p)
	}
	if low.ed != edition.Unknown {
		if err := edition.CheckSupported(low.ed, edition.AdmissionOptions{AllowUnstable: cs.cfg.allowUnstable}); err != nil {
			cs.addError(low, span.Span{}, CodeEditionUnsupported, err.Error())
		}
	}
	if low.pkg != "" {
		if !cs.syms.registerPackage(lf.Path, string(low.pkg), span.Span{}, cs.bag) {
			low.hadError = true
		}
	}

	adopter := prebuiltAdopter{
		cs:  cs,
		lf:  lf,
		df:  df,
		fdp: fdp,
		low: low,
	}
	return adopter.adoptAll()
}

type prebuiltFieldHint struct {
	fld          *loweredField
	typeFile     string
	extendeeFile string
}

type prebuiltAdopter struct {
	cs         *compilerState
	lf         *loadedFile
	df         *descriptor.File
	fdp        *descriptorpb.FileDescriptorProto
	low        *loweredFile
	fieldHints []prebuiltFieldHint
}

func descriptorParentFilePath(d protoreflect.Descriptor) string {
	if d != nil && d.ParentFile() != nil {
		return d.ParentFile().Path()
	}
	return ""
}

func (a *prebuiltAdopter) parentScope(d protoreflect.Descriptor) protoreflect.FullName {
	if p := d.Parent(); p != nil {
		if _, isFile := p.(protoreflect.FileDescriptor); !isFile {
			return p.FullName()
		}
	}
	return a.df.Package()
}

func (a *prebuiltAdopter) adoptAll() *loweredFile {
	topEnums := a.df.Enums()
	topEnumProtos := a.fdp.GetEnumType()
	for i := range topEnums.Len() {
		var ep *descriptorpb.EnumDescriptorProto
		if i < len(topEnumProtos) {
			ep = topEnumProtos[i]
		}
		a.low.enums = append(a.low.enums, a.adoptEnum(topEnums.Get(i), ep, nil))
	}

	topMsgs := a.df.Messages()
	topMsgProtos := a.fdp.GetMessageType()
	for i := range topMsgs.Len() {
		var mp *descriptorpb.DescriptorProto
		if i < len(topMsgProtos) {
			mp = topMsgProtos[i]
		}
		a.low.messages = append(a.low.messages, a.adoptMessage(topMsgs.Get(i), mp, nil))
	}

	topExts := a.df.Extensions()
	topExtProtos := a.fdp.GetExtension()
	for i := range topExts.Len() {
		var xp *descriptorpb.FieldDescriptorProto
		if i < len(topExtProtos) {
			xp = topExtProtos[i]
		}
		a.adoptExtension(topExts.Get(i), xp, nil)
	}

	a.adoptServices()
	a.linkFieldHints()
	return a.low
}

func (a *prebuiltAdopter) adoptEnum(
	ed protoreflect.EnumDescriptor,
	enumProto *descriptorpb.EnumDescriptorProto,
	containingMsg *loweredMessage,
) *loweredEnum {
	scope := a.parentScope(ed)
	enumRegOK := a.cs.syms.register(&Symbol{
		FullName: ed.FullName(),
		Name:     string(ed.Name()),
		Parent:   scope,
		Kind:     SymbolEnum,
		File:     a.lf.Path,
	}, a.cs.bag)
	if !enumRegOK {
		a.low.hadError = true
	}

	var effVis descriptorpb.SymbolVisibility
	var resFeats *descriptorpb.FeatureSet
	if ce, ok := ed.(*descriptor.Enum); ok {
		effVis = ce.EffectiveVisibility()
		resFeats = ce.ResolvedFeatures()
	}
	le := &loweredEnum{
		file:             a.low,
		proto:            enumProto,
		fullName:         ed.FullName(),
		containingMsg:    containingMsg,
		effectiveVis:     effVis,
		resolvedFeatures: resFeats,
	}
	vals := ed.Values()
	valProtos := enumProto.GetValue()
	for i := range vals.Len() {
		ev := vals.Get(i)
		var vp *descriptorpb.EnumValueDescriptorProto
		if i < len(valProtos) {
			vp = valProtos[i]
		}
		le.values = append(le.values, &loweredEnumValue{
			proto:    vp,
			fullName: ev.FullName(),
		})
		if !a.cs.syms.register(&Symbol{
			FullName:   ev.FullName(),
			Name:       string(ev.Name()),
			Parent:     scope,
			EnumParent: ed.FullName(),
			Kind:       SymbolEnumValue,
			File:       a.lf.Path,
		}, a.cs.bag) {
			a.low.hadError = true
		}
	}
	a.cs.recordLoweredEnum(a.lf.Path, ed.FullName(), le, enumRegOK)
	a.low.allEnums = append(a.low.allEnums, le)
	return le
}

func (a *prebuiltAdopter) adoptExtension(
	xd protoreflect.ExtensionDescriptor,
	extProto *descriptorpb.FieldDescriptorProto,
	containingMsg *loweredMessage,
) *loweredField {
	scope := a.parentScope(xd)
	if !a.cs.syms.register(&Symbol{
		FullName: xd.FullName(),
		Name:     string(xd.Name()),
		Parent:   scope,
		Kind:     SymbolExtension,
		File:     a.lf.Path,
	}, a.cs.bag) {
		a.low.hadError = true
	}
	var resFeats *descriptorpb.FeatureSet
	if cf, ok := xd.(*descriptor.Field); ok {
		resFeats = cf.ResolvedFeatures()
	}
	extLF := &loweredField{
		proto:            extProto,
		fullName:         xd.FullName(),
		containingMsg:    containingMsg,
		isExtension:      true,
		isGroup:          xd.Kind() == protoreflect.GroupKind,
		hasValidTag:      extProto.GetNumber() > 0,
		resolvedFeatures: resFeats,
	}
	typeFile := descriptorParentFilePath(xd.Message())
	if typeFile == "" {
		typeFile = descriptorParentFilePath(xd.Enum())
	}
	a.fieldHints = append(a.fieldHints, prebuiltFieldHint{
		fld:          extLF,
		typeFile:     typeFile,
		extendeeFile: descriptorParentFilePath(xd.ContainingMessage()),
	})
	a.low.allFields = append(a.low.allFields, extLF)
	a.low.extensions = append(a.low.extensions, extLF)
	return extLF
}

func (a *prebuiltAdopter) adoptMessage(
	md protoreflect.MessageDescriptor,
	msgProto *descriptorpb.DescriptorProto,
	parentMsg *loweredMessage,
) *loweredMessage {
	scope := a.parentScope(md)
	msgRegOK := a.cs.syms.register(&Symbol{
		FullName:    md.FullName(),
		Name:        string(md.Name()),
		Parent:      scope,
		Kind:        SymbolMessage,
		File:        a.lf.Path,
		IsMapEntry:  md.IsMapEntry(),
		IsSynthetic: md.IsMapEntry(),
	}, a.cs.bag)
	if !msgRegOK {
		a.low.hadError = true
	}

	var effVis descriptorpb.SymbolVisibility
	var resFeats *descriptorpb.FeatureSet
	var isMsgSet bool
	if cm, ok := md.(*descriptor.Message); ok {
		effVis = cm.EffectiveVisibility()
		resFeats = cm.ResolvedFeatures()
		isMsgSet = cm.IsMessageSet()
	}
	lm := &loweredMessage{
		file:             a.low,
		proto:            msgProto,
		fullName:         md.FullName(),
		parentMsg:        parentMsg,
		isSyntheticMap:   md.IsMapEntry(),
		isMessageSetHint: isMsgSet,
		effectiveVis:     effVis,
		resolvedFeatures: resFeats,
	}
	for _, xr := range msgProto.GetExtensionRange() {
		lm.extRanges = append(lm.extRanges, &loweredExtRange{
			proto:       xr,
			validSyntax: true,
		})
	}
	a.cs.recordLoweredMessage(a.lf.Path, md.FullName(), lm, msgRegOK)
	a.low.allMessages = append(a.low.allMessages, lm)

	a.adoptMessageOneofs(md, lm)

	enums := md.Enums()
	enumProtos := msgProto.GetEnumType()
	for i := range enums.Len() {
		var ep *descriptorpb.EnumDescriptorProto
		if i < len(enumProtos) {
			ep = enumProtos[i]
		}
		lm.nestedEnums = append(lm.nestedEnums, a.adoptEnum(enums.Get(i), ep, lm))
	}

	nested := md.Messages()
	nestedProtos := msgProto.GetNestedType()
	for i := range nested.Len() {
		var np *descriptorpb.DescriptorProto
		if i < len(nestedProtos) {
			np = nestedProtos[i]
		}
		lm.nestedMsgs = append(lm.nestedMsgs, a.adoptMessage(nested.Get(i), np, lm))
	}

	a.adoptMessageFields(md, msgProto, lm)

	exts := md.Extensions()
	extProtos := msgProto.GetExtension()
	for i := range exts.Len() {
		var xp *descriptorpb.FieldDescriptorProto
		if i < len(extProtos) {
			xp = extProtos[i]
		}
		a.adoptExtension(exts.Get(i), xp, lm)
	}
	return lm
}

func (a *prebuiltAdopter) adoptMessageOneofs(md protoreflect.MessageDescriptor, lm *loweredMessage) {
	oneofs := md.Oneofs()
	for i := range oneofs.Len() {
		oo := oneofs.Get(i)
		if !oo.IsSynthetic() {
			lm.realOneofCount++
		}
		if !a.cs.syms.register(&Symbol{
			FullName:    oo.FullName(),
			Name:        string(oo.Name()),
			Parent:      md.FullName(),
			Kind:        SymbolOneof,
			File:        a.lf.Path,
			IsSynthetic: oo.IsSynthetic(),
		}, a.cs.bag) {
			a.low.hadError = true
		}
	}
}

func (a *prebuiltAdopter) adoptMessageFields(
	md protoreflect.MessageDescriptor,
	msgProto *descriptorpb.DescriptorProto,
	lm *loweredMessage,
) {
	fields := md.Fields()
	fieldProtos := msgProto.GetField()
	for i := range fields.Len() {
		fd := fields.Get(i)
		var fp *descriptorpb.FieldDescriptorProto
		if i < len(fieldProtos) {
			fp = fieldProtos[i]
		}
		if !a.cs.syms.register(&Symbol{
			FullName:    fd.FullName(),
			Name:        string(fd.Name()),
			Parent:      md.FullName(),
			Kind:        SymbolField,
			File:        a.lf.Path,
			IsSynthetic: md.IsMapEntry(),
		}, a.cs.bag) {
			a.low.hadError = true
		}
		var fldFeats *descriptorpb.FeatureSet
		if cf, ok := fd.(*descriptor.Field); ok {
			fldFeats = cf.ResolvedFeatures()
		}
		fldLF := &loweredField{
			proto:            fp,
			fullName:         fd.FullName(),
			containingMsg:    lm,
			isGroup:          fd.Kind() == protoreflect.GroupKind,
			isMap:            fd.IsMap(),
			isMapEntryPart:   md.IsMapEntry(),
			hasValidTag:      fp.GetNumber() > 0,
			resolvedFeatures: fldFeats,
		}
		typeFile := descriptorParentFilePath(fd.Message())
		if typeFile == "" {
			typeFile = descriptorParentFilePath(fd.Enum())
		}
		a.fieldHints = append(a.fieldHints, prebuiltFieldHint{
			fld:      fldLF,
			typeFile: typeFile,
		})
		lm.fields = append(lm.fields, fldLF)
		a.low.allFields = append(a.low.allFields, fldLF)
	}
}

func (a *prebuiltAdopter) adoptServices() {
	svcs := a.df.Services()
	svcProtos := a.fdp.GetService()
	for i := range svcs.Len() {
		sd := svcs.Get(i)
		var sp *descriptorpb.ServiceDescriptorProto
		if i < len(svcProtos) {
			sp = svcProtos[i]
		}
		if !a.cs.syms.register(&Symbol{
			FullName: sd.FullName(),
			Name:     string(sd.Name()),
			Parent:   a.low.pkg,
			Kind:     SymbolService,
			File:     a.lf.Path,
		}, a.cs.bag) {
			a.low.hadError = true
		}
		ls := &loweredService{
			file:     a.low,
			proto:    sp,
			fullName: sd.FullName(),
		}
		meths := sd.Methods()
		methProtos := sp.GetMethod()
		for j := range meths.Len() {
			mtd := meths.Get(j)
			var mp *descriptorpb.MethodDescriptorProto
			if j < len(methProtos) {
				mp = methProtos[j]
			}
			if !a.cs.syms.register(&Symbol{
				FullName: mtd.FullName(),
				Name:     string(mtd.Name()),
				Parent:   sd.FullName(),
				Kind:     SymbolMethod,
				File:     a.lf.Path,
			}, a.cs.bag) {
				a.low.hadError = true
			}
			ls.methods = append(ls.methods, &loweredMethod{
				proto:    mp,
				fullName: mtd.FullName(),
			})
		}
		a.low.services = append(a.low.services, ls)
	}
}

func (a *prebuiltAdopter) linkFieldHints() {
	for _, hint := range a.fieldHints {
		fld := hint.fld
		if tn := strings.TrimPrefix(fld.proto.GetTypeName(), "."); tn != "" {
			fn := protoreflect.FullName(tn)
			fld.resolvedMsg = a.cs.lookupLoweredMessage(hint.typeFile, fn)
			fld.resolvedEnum = a.cs.lookupLoweredEnum(hint.typeFile, fn)
		}
		if fld.isExtension {
			if extName := strings.TrimPrefix(fld.proto.GetExtendee(), "."); extName != "" {
				extFN := protoreflect.FullName(extName)
				fld.extendeeMsg = a.cs.lookupLoweredMessage(hint.extendeeFile, extFN)
				if fld.hasValidTag {
					if sym := a.cs.syms.lookupInFilePtr(a.lf.Path, fld.fullName); sym != nil && sym.Kind == SymbolExtension {
						a.low.wktExtNums = append(a.low.wktExtNums, wktExtNumEntry{
							extendee: extFN,
							num:      fld.proto.GetNumber(),
							sym:      sym,
						})
					}
				}
			}
		}
	}
}

func importsMatchBuilt(df *descriptor.File, built map[string]*descriptor.File) bool {
	if df == nil {
		return false
	}
	imps := df.Imports()
	for i := range imps.Len() {
		imp := imps.Get(i)
		if b, ok := built[imp.Path()]; !ok || b != imp.FileDescriptor {
			return false
		}
	}
	optImps := df.OptionImports()
	for i := range optImps.Len() {
		oimp := optImps.Get(i)
		if oimp.IsPlaceholder() {
			if built[oimp.Path()] != nil {
				return false
			}
		} else if b, ok := built[oimp.Path()]; !ok || b != oimp.FileDescriptor {
			return false
		}
	}
	return true
}

func lookupFallbackFile(fb descriptor.FallbackResolver, path string) (protoreflect.FileDescriptor, bool) {
	if fb == nil {
		return nil, false
	}
	fd, err := fb.FindFileByPath(path)
	if err != nil || fd == nil || fd.IsPlaceholder() {
		return nil, false
	}
	return fd, true
}

type partialSetBuilder struct {
	protoReg      *protoregistry.Files
	builtByPath   map[string]*descriptor.File
	builtList     []*descriptor.File
	globalClaimed map[protoreflect.FullName]bool
	regPkgs       map[protoreflect.FullName]bool
	baseFallback  descriptor.FallbackResolver
}

func (b *partialSetBuilder) findFallbackFile(path string) (protoreflect.FileDescriptor, error) {
	if df, ok := b.builtByPath[path]; ok && df != nil {
		return df, nil
	}
	if b.baseFallback != nil {
		return b.baseFallback.FindFileByPath(path)
	}
	return nil, protoregistry.NotFound
}

func (b *partialSetBuilder) recordBuiltFile(path string, df *descriptor.File) {
	_ = b.protoReg.RegisterFile(df)
	b.builtByPath[path] = df
	b.builtList = append(b.builtList, df)
	for p := df.Package(); p != ""; p = p.Parent() {
		b.regPkgs[p] = true
	}
	for i, enums := 0, df.Enums(); i < enums.Len(); i++ {
		ed := enums.Get(i)
		b.globalClaimed[ed.FullName()] = true
		for j, vals := 0, ed.Values(); j < vals.Len(); j++ {
			b.globalClaimed[vals.Get(j).FullName()] = true
		}
	}
	for i, msgs := 0, df.Messages(); i < msgs.Len(); i++ {
		b.globalClaimed[msgs.Get(i).FullName()] = true
	}
	for i, exts := 0, df.Extensions(); i < exts.Len(); i++ {
		b.globalClaimed[exts.Get(i).FullName()] = true
	}
	for i, svcs := 0, df.Services(); i < svcs.Len(); i++ {
		b.globalClaimed[svcs.Get(i).FullName()] = true
	}
}

// orderPartialFilesByTier partitions files into 3 dependency-respecting priority
// tiers so unrelated broken user buffers never preempt canonical WKT (tier 0) or
// prebuilt Options.Descriptors (tier 1) symbols in descriptor.NewPartialSet.
func orderPartialFilesByTier(filesOrder []*loweredFile) []*loweredFile {
	lowByPath := make(map[string]*loweredFile, len(filesOrder))
	tierByPath := make(map[string]int, len(filesOrder))
	for _, low := range filesOrder {
		lowByPath[low.lf.Path] = low
		tierByPath[low.lf.Path] = 2
	}
	for _, low := range filesOrder {
		if low.isCanonicalWKT() {
			propagatePartialTier(low.lf.Path, 0, tierByPath, lowByPath)
		}
	}
	for _, low := range filesOrder {
		if low.lf.Prebuilt != nil {
			propagatePartialTier(low.lf.Path, 1, tierByPath, lowByPath)
		}
	}
	ordered := make([]*loweredFile, 0, len(filesOrder))
	for tier := 0; tier <= 2; tier++ {
		for _, low := range filesOrder {
			if tierByPath[low.lf.Path] == tier {
				ordered = append(ordered, low)
			}
		}
	}
	return ordered
}

func propagatePartialTier(p string, tier int, tierByPath map[string]int, lowByPath map[string]*loweredFile) {
	cur, ok := tierByPath[p]
	if !ok || cur <= tier {
		return
	}
	tierByPath[p] = tier
	if low := lowByPath[p]; low != nil && low.fdp != nil {
		for _, dep := range low.fdp.GetDependency() {
			propagatePartialTier(dep, tier, tierByPath, lowByPath)
		}
		for _, odep := range low.fdp.GetOptionDependency() {
			propagatePartialTier(odep, tier, tierByPath, lowByPath)
		}
	}
}

// buildPartialDescriptorSet incrementally materializes each file in topological
// order so healthy dependencies and siblings always build cleanly, and even
// partially broken files materialize best-effort *descriptor.File instances.
func buildPartialDescriptorSet(
	filesOrder []*loweredFile,
	alreadyBuilt map[string]*descriptor.File,
	canReuseExact bool,
	buildOpts descriptor.BuildOptions,
	syms *SymbolTable,
) *descriptor.Set {
	builder := &partialSetBuilder{
		protoReg:      new(protoregistry.Files),
		builtByPath:   make(map[string]*descriptor.File, len(filesOrder)),
		builtList:     make([]*descriptor.File, 0, len(filesOrder)),
		globalClaimed: make(map[protoreflect.FullName]bool),
		regPkgs:       make(map[protoreflect.FullName]bool),
		baseFallback:  buildOpts.Fallback,
	}
	partialBuildOpts := buildOpts
	partialBuildOpts.Fallback = descriptor.FallbackFunc(builder.findFallbackFile)

	for _, low := range orderPartialFilesByTier(filesOrder) {
		isImmutableTier := low.isImmutableTier()
		canReuse := canReuseExact && alreadyBuilt[low.lf.Path] != nil &&
			((low.fromCanonicalWKT && low.lf.Prebuilt == nil) || (!low.hadError && (low.fromCanonicalWKT || low.builtExact)))
		if canReuse {
			df := alreadyBuilt[low.lf.Path]
			if importsMatchBuilt(df, builder.builtByPath) {
				builder.recordBuiltFile(low.lf.Path, df)
				continue
			}
		}
		canTryExact := !low.hadError || isImmutableTier
		if canTryExact {
			for _, dep := range low.fdp.GetDependency() {
				if _, ok := builder.builtByPath[dep]; !ok {
					if _, fbOK := lookupFallbackFile(builder.baseFallback, dep); !fbOK {
						canTryExact = false
						break
					}
				}
			}
		}

		if canTryExact {
			if df, err := descriptor.BuildFile(proto.Clone(low.fdp).(*descriptorpb.FileDescriptorProto), builder.protoReg, partialBuildOpts, low.ann); err == nil {
				builder.recordBuiltFile(low.lf.Path, df)
				continue
			}
		}
		sanitized, sanitizedAnn := sanitizePartialFileProto(
			low.fdp,
			low.ann,
			builder.builtByPath,
			partialBuildOpts,
			builder.globalClaimed,
			builder.regPkgs,
			syms,
		)
		if df, err := descriptor.BuildFile(sanitized, builder.protoReg, partialBuildOpts, sanitizedAnn); err == nil && df != nil {
			builder.recordBuiltFile(low.lf.Path, df)
		}
	}

	set, err := descriptor.NewPartialSet(builder.builtList...)
	if err != nil {
		return nil
	}
	return set
}

func (low *loweredFile) isCanonicalWKT() bool {
	if low == nil {
		return false
	}
	if low.fromCanonicalWKT && (low.lf == nil || low.lf.Prebuilt == nil) {
		return true
	}
	return low.lf != nil && low.lf.isCanonicalWKTClosure && low.lf.Prebuilt == nil
}

func (low *loweredFile) isImmutableTier() bool {
	return low != nil && (low.isCanonicalWKT() || low.fromCanonicalWKT || (low.lf != nil && low.lf.Prebuilt != nil))
}

func remapSourcePath(oldP []int32, remaps map[string][]int32) ([]int32, bool) {
	newP := slices.Clone(oldP)
	if len(remaps) == 0 {
		return newP, true
	}
	for pos := 1; pos <= len(oldP); pos++ {
		table, ok := remaps[descriptor.SourcePathKey(oldP[:pos])]
		if !ok {
			continue
		}
		if pos >= len(oldP) {
			break
		}
		oldIdx := int(oldP[pos])
		if oldIdx < 0 || oldIdx >= len(table) || table[oldIdx] < 0 {
			return nil, false
		}
		newP[pos] = table[oldIdx]
	}
	return newP, true
}

func remapSourceCodeInfo(orig *descriptorpb.SourceCodeInfo, remaps map[string][]int32) *descriptorpb.SourceCodeInfo {
	if orig == nil {
		return nil
	}
	if len(remaps) == 0 {
		return proto.Clone(orig).(*descriptorpb.SourceCodeInfo)
	}
	var kept []*descriptorpb.SourceCodeInfo_Location
	for _, loc := range orig.GetLocation() {
		newP, ok := remapSourcePath(loc.GetPath(), remaps)
		if !ok {
			continue
		}
		clonedLoc := proto.Clone(loc).(*descriptorpb.SourceCodeInfo_Location)
		clonedLoc.Path = newP
		kept = append(kept, clonedLoc)
	}
	return &descriptorpb.SourceCodeInfo{Location: kept}
}

func lookupFeatureSetAtOptionsPath(fdp *descriptorpb.FileDescriptorProto, p []int32) *descriptorpb.FeatureSet {
	if fdp == nil || len(p) == 0 {
		return nil
	}
	switch p[0] {
	case descriptor.PathFileOptions:
		if len(p) == 1 {
			return fdp.GetOptions().GetFeatures()
		}
	case descriptor.PathFileEnumType:
		if len(p) >= 2 && int(p[1]) >= 0 && int(p[1]) < len(fdp.GetEnumType()) {
			return lookupEnumFeatureSetAtPath(fdp.GetEnumType()[p[1]], p[2:])
		}
	case descriptor.PathFileService:
		if len(p) >= 2 && int(p[1]) >= 0 && int(p[1]) < len(fdp.GetService()) {
			sdp := fdp.GetService()[p[1]]
			if len(p) == 3 && p[2] == descriptor.PathServiceOptions {
				return sdp.GetOptions().GetFeatures()
			}
			if len(p) == 5 && p[2] == descriptor.PathServiceMethod &&
				int(p[3]) >= 0 && int(p[3]) < len(sdp.GetMethod()) && p[4] == descriptor.PathMethodOptions {
				return sdp.GetMethod()[p[3]].GetOptions().GetFeatures()
			}
		}
	case descriptor.PathFileExtension:
		if len(p) == 3 && int(p[1]) >= 0 && int(p[1]) < len(fdp.GetExtension()) && p[2] == descriptor.PathFieldOptions {
			return fdp.GetExtension()[p[1]].GetOptions().GetFeatures()
		}
	case descriptor.PathFileMessageType:
		if len(p) >= 2 && int(p[1]) >= 0 && int(p[1]) < len(fdp.GetMessageType()) {
			return lookupMessageFeatureSetAtPath(fdp.GetMessageType()[p[1]], p[2:])
		}
	}
	return nil
}

func lookupEnumFeatureSetAtPath(edp *descriptorpb.EnumDescriptorProto, rem []int32) *descriptorpb.FeatureSet {
	if edp == nil {
		return nil
	}
	if len(rem) == 1 && rem[0] == descriptor.PathEnumOptions {
		return edp.GetOptions().GetFeatures()
	}
	if len(rem) == 3 && rem[0] == descriptor.PathEnumValue &&
		int(rem[1]) >= 0 && int(rem[1]) < len(edp.GetValue()) && rem[2] == descriptor.PathEnumValueOptions {
		return edp.GetValue()[rem[1]].GetOptions().GetFeatures()
	}
	return nil
}

func lookupMessageFeatureSetAtPath(mdp *descriptorpb.DescriptorProto, rem []int32) *descriptorpb.FeatureSet {
	if mdp == nil || len(rem) == 0 {
		return nil
	}
	switch rem[0] {
	case descriptor.PathMessageOptions:
		if len(rem) == 1 {
			return mdp.GetOptions().GetFeatures()
		}
	case descriptor.PathMessageField:
		if len(rem) == 3 && int(rem[1]) >= 0 && int(rem[1]) < len(mdp.GetField()) && rem[2] == descriptor.PathFieldOptions {
			return mdp.GetField()[rem[1]].GetOptions().GetFeatures()
		}
	case descriptor.PathMessageExtension:
		if len(rem) == 3 && int(rem[1]) >= 0 && int(rem[1]) < len(mdp.GetExtension()) && rem[2] == descriptor.PathFieldOptions {
			return mdp.GetExtension()[rem[1]].GetOptions().GetFeatures()
		}
	case descriptor.PathMessageOneofDecl:
		if len(rem) == 3 && int(rem[1]) >= 0 && int(rem[1]) < len(mdp.GetOneofDecl()) && rem[2] == descriptor.PathOneofOptions {
			return mdp.GetOneofDecl()[rem[1]].GetOptions().GetFeatures()
		}
	case descriptor.PathMessageExtensionRange:
		if len(rem) == 3 && int(rem[1]) >= 0 && int(rem[1]) < len(mdp.GetExtensionRange()) && rem[2] == descriptor.PathExtensionRangeOptions {
			return mdp.GetExtensionRange()[rem[1]].GetOptions().GetFeatures()
		}
	case descriptor.PathMessageEnumType:
		if len(rem) >= 2 && int(rem[1]) >= 0 && int(rem[1]) < len(mdp.GetEnumType()) {
			return lookupEnumFeatureSetAtPath(mdp.GetEnumType()[rem[1]], rem[2:])
		}
	case descriptor.PathMessageNestedType:
		if len(rem) >= 2 && int(rem[1]) >= 0 && int(rem[1]) < len(mdp.GetNestedType()) {
			return lookupMessageFeatureSetAtPath(mdp.GetNestedType()[rem[1]], rem[2:])
		}
	}
	return nil
}

func sanitizePartialFileProto(
	orig *descriptorpb.FileDescriptorProto,
	origAnn *descriptor.SourceAnnotations,
	builtByPath map[string]*descriptor.File,
	buildOpts descriptor.BuildOptions,
	globalClaimed map[protoreflect.FullName]bool,
	regPkgs map[protoreflect.FullName]bool,
	syms *SymbolTable,
) (*descriptorpb.FileDescriptorProto, *descriptor.SourceAnnotations) {
	s := newPartialSanitizer(orig, origAnn, builtByPath, buildOpts, globalClaimed, regPkgs, syms)
	return s.sanitize()
}

type partialMsgPaths struct {
	oldPath []int32
	newPath []int32
}

type partialKeptService struct {
	sdp        *descriptorpb.ServiceDescriptorProto
	svcFN      protoreflect.FullName
	oldSvcPath []int32
	newSvcPath []int32
	svcFeat    *descriptorpb.FeatureSet
}

type partialSanitizer struct {
	fdp              *descriptorpb.FileDescriptorProto
	origAnn          *descriptor.SourceAnnotations
	newAnn           *descriptor.SourceAnnotations
	builtByPath      map[string]*descriptor.File
	buildOpts        descriptor.BuildOptions
	fallback         descriptor.FallbackResolver
	globalClaimed    map[protoreflect.FullName]bool
	regPkgs          map[protoreflect.FullName]bool
	syms             *SymbolTable
	filePath         string
	pkg              protoreflect.FullName
	ed               edition.Edition
	featRes          *edition.Resolver
	fileResolvedFeat *descriptorpb.FeatureSet

	pathRemaps        map[string][]int32
	pass2FeatPtrs     map[*descriptorpb.FeatureSet]bool
	visKind           map[protoreflect.FullName]SymbolKind
	enumVals          map[protoreflect.FullName]map[string]bool
	knownMessageSets  map[protoreflect.FullName]bool
	seenVisDep        map[string]bool
	claimedKind       map[protoreflect.FullName]SymbolKind
	localNonEnumNames map[protoreflect.FullName]bool
	msgPathMap        map[*descriptorpb.DescriptorProto]partialMsgPaths
	extUsedNums       map[string]map[int32]bool
	nextSynNum        int32
}

func newPartialSanitizer(
	orig *descriptorpb.FileDescriptorProto,
	origAnn *descriptor.SourceAnnotations,
	builtByPath map[string]*descriptor.File,
	buildOpts descriptor.BuildOptions,
	globalClaimed map[protoreflect.FullName]bool,
	regPkgs map[protoreflect.FullName]bool,
	syms *SymbolTable,
) *partialSanitizer {
	fdp := proto.Clone(orig).(*descriptorpb.FileDescriptorProto)
	var newAnn *descriptor.SourceAnnotations
	if origAnn != nil {
		newAnn = &descriptor.SourceAnnotations{
			FileMeta:          origAnn.FileMeta,
			ReferencedSymbols: slices.Clone(origAnn.ReferencedSymbols),
		}
	}

	ed, edErr := edition.FromFileDescriptorProto(fdp)
	if edErr != nil {
		ed = edition.Proto2
	}
	if clamped, ok := effectiveFeatureEdition(ed, buildOpts.AllowUnstable); !ok || edErr != nil {
		ed = clamped
		syn, edPB := ed.DescriptorSyntaxAndEdition()
		fdp.Syntax = syn
		fdp.Edition = edPB
	}
	featRes, _ := edition.NewResolver(ed, buildOpts.FeatureDefaults)

	var pass2FeatPtrs map[*descriptorpb.FeatureSet]bool
	if origAnn != nil {
		for _, p := range origAnn.Pass2OnlyFeaturesPaths() {
			if fs := lookupFeatureSetAtOptionsPath(fdp, p); fs != nil {
				if pass2FeatPtrs == nil {
					pass2FeatPtrs = make(map[*descriptorpb.FeatureSet]bool)
				}
				pass2FeatPtrs[fs] = true
			}
		}
	}

	s := &partialSanitizer{
		fdp:               fdp,
		origAnn:           origAnn,
		newAnn:            newAnn,
		builtByPath:       builtByPath,
		buildOpts:         buildOpts,
		fallback:          buildOpts.Fallback,
		globalClaimed:     globalClaimed,
		regPkgs:           regPkgs,
		syms:              syms,
		filePath:          fdp.GetName(),
		pkg:               protoreflect.FullName(fdp.GetPackage()),
		ed:                ed,
		featRes:           featRes,
		pathRemaps:        make(map[string][]int32),
		pass2FeatPtrs:     pass2FeatPtrs,
		visKind:           make(map[protoreflect.FullName]SymbolKind),
		enumVals:          make(map[protoreflect.FullName]map[string]bool),
		knownMessageSets:  make(map[protoreflect.FullName]bool),
		seenVisDep:        make(map[string]bool),
		claimedKind:       make(map[protoreflect.FullName]SymbolKind),
		localNonEnumNames: make(map[protoreflect.FullName]bool),
		msgPathMap:        make(map[*descriptorpb.DescriptorProto]partialMsgPaths),
		extUsedNums:       make(map[string]map[int32]bool),
		nextSynNum:        maxNormalFieldNumber,
	}
	if fdp.Options != nil {
		s.fileResolvedFeat = s.sanitizeFeatures(nil, &fdp.Options.Features)
	} else {
		s.fileResolvedFeat = s.sanitizeFeatures(nil, nil)
	}
	return s
}

func (s *partialSanitizer) sanitize() (*descriptorpb.FileDescriptorProto, *descriptor.SourceAnnotations) {
	s.sanitizeDependencies()
	s.indexVisibleDependencies()
	s.prescanLocalNonEnumNames()

	s.fdp.EnumType = s.sanitizeEnumList(s.fdp.GetEnumType(), s.pkg, s.fileResolvedFeat, nil, nil, descriptor.PathFileEnumType, true)
	s.fdp.MessageType = s.collectMessages(s.fdp.GetMessageType(), s.pkg, s.fileResolvedFeat, nil, nil, descriptor.PathFileMessageType, nil)
	keptSvcEntries := s.collectServices()

	s.prescanExtensionNumbers()
	for _, mdp := range s.fdp.GetMessageType() {
		s.sanitizeMessageBody(mdp, s.pkg, s.fileResolvedFeat)
	}
	s.fdp.Extension = s.sanitizeExtensions(s.fdp.GetExtension(), s.pkg, s.fileResolvedFeat, nil, nil, descriptor.PathFileExtension)
	s.fdp.Service = s.sanitizeServiceMethods(keptSvcEntries)
	s.fdp.SourceCodeInfo = remapSourceCodeInfo(s.fdp.SourceCodeInfo, s.pathRemaps)
	if s.origAnn != nil && s.newAnn != nil {
		for _, oldP := range s.origAnn.Pass2OnlyFeaturesPaths() {
			if newP, ok := remapSourcePath(oldP, s.pathRemaps); ok && lookupFeatureSetAtOptionsPath(s.fdp, newP) != nil {
				s.newAnn.RecordPass2OnlyFeaturesPath(newP)
			}
		}
	}
	return s.fdp, s.newAnn
}

func (s *partialSanitizer) copyMeta(oldPath, newPath []int32) {
	if s.origAnn == nil || s.newAnn == nil {
		return
	}
	meta := s.origAnn.MetaForPath(oldPath)
	if !meta.Span.IsEmpty() || !meta.NameSpan.IsEmpty() || !meta.Node.IsZero() {
		s.newAnn.RecordMeta(newPath, meta)
	}
}

func (s *partialSanitizer) setPathRemap(parentOldPath []int32, fieldTag int32, remap []int32) {
	for i, v := range remap {
		if v != int32(i) {
			key := descriptor.SourcePathKey(append(slices.Clone(parentOldPath), fieldTag))
			s.pathRemaps[key] = remap
			return
		}
	}
}

func (s *partialSanitizer) sanitizeFeatures(parent *descriptorpb.FeatureSet, child **descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
	if child != nil && *child != nil && !s.pass2FeatPtrs[*child] {
		if !s.ed.IsEditions() || s.featRes == nil {
			*child = nil
		} else if merged, mErr := s.featRes.Merge(parent, *child); mErr == nil {
			return merged
		} else {
			*child = nil
		}
	}
	if s.featRes != nil && s.ed.IsEditions() {
		base, _ := s.featRes.Merge(parent, nil)
		return base
	}
	return parent
}

func (s *partialSanitizer) hasDependency(p string) bool {
	if _, ok := s.builtByPath[p]; ok {
		return true
	}
	_, ok := lookupFallbackFile(s.fallback, p)
	return ok
}

func (s *partialSanitizer) sanitizeDependencies() {
	pubPosByOldDep := make(map[int32]int, len(s.fdp.GetPublicDependency()))
	pubRemap := make([]int32, len(s.fdp.GetPublicDependency()))
	for pos, idx := range s.fdp.GetPublicDependency() {
		pubRemap[pos] = -1
		if _, dup := pubPosByOldDep[idx]; !dup {
			pubPosByOldDep[idx] = pos
		}
	}
	weakPosByOldDep := make(map[int32]int, len(s.fdp.GetWeakDependency()))
	weakRemap := make([]int32, len(s.fdp.GetWeakDependency()))
	for pos, idx := range s.fdp.GetWeakDependency() {
		weakRemap[pos] = -1
		if _, dup := weakPosByOldDep[idx]; !dup {
			weakPosByOldDep[idx] = pos
		}
	}
	depRemap := make([]int32, len(s.fdp.GetDependency()))
	var newDeps []string
	var newPub, newWeak []int32
	for i, dep := range s.fdp.GetDependency() {
		if s.hasDependency(dep) {
			newIdx := int32(len(newDeps))
			depRemap[i] = newIdx
			newDeps = append(newDeps, dep)
			if pubPos, ok := pubPosByOldDep[int32(i)]; ok {
				pubRemap[pubPos] = int32(len(newPub))
				newPub = append(newPub, newIdx)
			}
			if weakPos, ok := weakPosByOldDep[int32(i)]; ok {
				weakRemap[weakPos] = int32(len(newWeak))
				newWeak = append(newWeak, newIdx)
			}
		} else {
			depRemap[i] = -1
		}
	}
	s.setPathRemap(nil, descriptor.PathFileDependency, depRemap)
	s.setPathRemap(nil, descriptor.PathFilePublicDependency, pubRemap)
	s.setPathRemap(nil, descriptor.PathFileWeakDependency, weakRemap)
	s.fdp.Dependency = newDeps
	s.fdp.PublicDependency = newPub
	s.fdp.WeakDependency = newWeak

	optDepRemap := make([]int32, len(s.fdp.GetOptionDependency()))
	var newOptDeps []string
	droppedOptDep := false
	for i, odep := range s.fdp.GetOptionDependency() {
		if s.hasDependency(odep) {
			optDepRemap[i] = int32(len(newOptDeps))
			newOptDeps = append(newOptDeps, odep)
		} else {
			optDepRemap[i] = -1
			droppedOptDep = true
		}
	}
	s.setPathRemap(nil, descriptor.PathFileOptionDependency, optDepRemap)
	s.fdp.OptionDependency = newOptDeps
	if droppedOptDep && s.fdp.Options != nil {
		s.fdp.Options.UninterpretedOption = nil
	}
}

// indexVisibleDependencies mirrors descriptor.BuildFile's last-writer-wins
// symbol table across visible runtime dependencies (`dependency` + transitive
// `public_dependency`).
func (s *partialSanitizer) indexVisibleDependencies() {
	for _, dep := range s.fdp.GetDependency() {
		if df, ok := s.builtByPath[dep]; ok {
			s.indexVisibleFile(df)
		} else if fbFD, ok := lookupFallbackFile(s.fallback, dep); ok {
			s.indexVisibleFile(fbFD)
		}
	}
}

func (s *partialSanitizer) indexVisibleFile(fd protoreflect.FileDescriptor) {
	if fd == nil || fd.IsPlaceholder() || s.seenVisDep[fd.Path()] {
		return
	}
	s.seenVisDep[fd.Path()] = true
	descriptor.ForEachEnumInFile(fd, func(ed protoreflect.EnumDescriptor) bool {
		fn := ed.FullName()
		s.visKind[fn] = SymbolEnum
		vals := ed.Values()
		vset := make(map[string]bool, vals.Len())
		for j := range vals.Len() {
			vset[string(vals.Get(j).Name())] = true
		}
		s.enumVals[fn] = vset
		return true
	})
	for i, svcs := 0, fd.Services(); i < svcs.Len(); i++ {
		if sd := svcs.Get(i); sd != nil {
			s.visKind[sd.FullName()] = SymbolService
		}
	}
	descriptor.ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
		fn := md.FullName()
		s.visKind[fn] = SymbolMessage
		opts, ok := md.Options().(*descriptorpb.MessageOptions)
		s.knownMessageSets[fn] = ok && opts.GetMessageSetWireFormat()
		return true
	})
	for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
		if imps.Get(i).IsPublic {
			s.indexVisibleFile(imps.Get(i).FileDescriptor)
		}
	}
}

func (s *partialSanitizer) prescanLocalNonEnumNames() {
	s.prescanMessageNonEnumNames(s.fdp.GetMessageType(), s.pkg)
	for _, ext := range s.fdp.GetExtension() {
		if ext.GetName() != "" {
			s.localNonEnumNames[descriptor.JoinFullName(s.pkg, ext.GetName())] = true
		}
	}
	for _, sdp := range s.fdp.GetService() {
		if sdp.GetName() != "" {
			s.localNonEnumNames[descriptor.JoinFullName(s.pkg, sdp.GetName())] = true
		}
	}
}

func (s *partialSanitizer) prescanMessageNonEnumNames(msgs []*descriptorpb.DescriptorProto, scope protoreflect.FullName) {
	for _, mdp := range msgs {
		if mdp.GetName() == "" {
			continue
		}
		fn := descriptor.JoinFullName(scope, mdp.GetName())
		s.localNonEnumNames[fn] = true
		for _, ext := range mdp.GetExtension() {
			if ext.GetName() != "" {
				s.localNonEnumNames[descriptor.JoinFullName(fn, ext.GetName())] = true
			}
		}
		s.prescanMessageNonEnumNames(mdp.GetNestedType(), fn)
	}
}

func (s *partialSanitizer) wouldClaim(fn protoreflect.FullName, wantKind SymbolKind) bool {
	if fn == "" {
		return false
	}
	if prev := s.claimedKind[fn]; prev != 0 {
		if wantKind != SymbolEnumValue || prev != SymbolEnumValue {
			return false
		}
	}
	if wantKind == SymbolEnumValue && s.localNonEnumNames[fn] {
		return false
	}
	if s.syms != nil {
		if sym, ok := s.syms.LookupInFile(s.filePath, fn); ok && sym.Kind != wantKind {
			return false
		}
	}
	return true
}

func (s *partialSanitizer) canClaim(fn protoreflect.FullName, wantKind SymbolKind) bool {
	if !s.wouldClaim(fn, wantKind) {
		return false
	}
	if s.claimedKind[fn] == 0 {
		s.claimedKind[fn] = wantKind
	}
	return true
}

func (s *partialSanitizer) sanitizeEnumList(
	enums []*descriptorpb.EnumDescriptorProto,
	scope protoreflect.FullName,
	parentFeat *descriptorpb.FeatureSet,
	parentOldPath, parentNewPath []int32,
	enumFieldTag int32,
	isTopLevel bool,
) []*descriptorpb.EnumDescriptorProto {
	enumRemap := make([]int32, len(enums))
	var kept []*descriptorpb.EnumDescriptorProto
	for oldIdx, edp := range enums {
		if edp.GetName() == "" {
			enumRemap[oldIdx] = -1
			continue
		}
		enumFN := descriptor.JoinFullName(scope, edp.GetName())
		if !s.canClaim(enumFN, SymbolEnum) {
			enumRemap[oldIdx] = -1
			continue
		}
		newIdx := int32(len(kept))
		enumRemap[oldIdx] = newIdx
		oldEnumPath := append(slices.Clone(parentOldPath), enumFieldTag, int32(oldIdx))
		newEnumPath := append(slices.Clone(parentNewPath), enumFieldTag, newIdx)
		s.copyMeta(oldEnumPath, newEnumPath)

		enumFeat := parentFeat
		if edp.Options != nil {
			enumFeat = s.sanitizeFeatures(parentFeat, &edp.Options.Features)
		}
		valRemap := make([]int32, len(edp.GetValue()))
		vset := make(map[string]bool, len(edp.GetValue()))
		var vals []*descriptorpb.EnumValueDescriptorProto
		for vOldIdx, v := range edp.GetValue() {
			if v.GetName() != "" && !vset[v.GetName()] &&
				s.canClaim(descriptor.JoinFullName(scope, v.GetName()), SymbolEnumValue) {
				vNewIdx := int32(len(vals))
				valRemap[vOldIdx] = vNewIdx
				s.copyMeta(
					append(slices.Clone(oldEnumPath), descriptor.PathEnumValue, int32(vOldIdx)),
					append(slices.Clone(newEnumPath), descriptor.PathEnumValue, vNewIdx),
				)
				if v.Options != nil {
					_ = s.sanitizeFeatures(enumFeat, &v.Options.Features)
				}
				vset[v.GetName()] = true
				vals = append(vals, v)
			} else {
				valRemap[vOldIdx] = -1
			}
		}
		s.setPathRemap(oldEnumPath, descriptor.PathEnumValue, valRemap)
		if len(vals) == 0 {
			vals = []*descriptorpb.EnumValueDescriptorProto{
				s.synthesizeZeroEnumValue(edp.GetName(), scope, vset, isTopLevel),
			}
		}
		s.enumVals[enumFN] = vset
		edp.Value = vals
		s.visKind[enumFN] = SymbolEnum
		kept = append(kept, edp)
	}
	s.setPathRemap(parentOldPath, enumFieldTag, enumRemap)
	return kept
}

func (s *partialSanitizer) synthesizeZeroEnumValue(
	enumName string,
	scope protoreflect.FullName,
	vset map[string]bool,
	isTopLevel bool,
) *descriptorpb.EnumValueDescriptorProto {
	baseSyn := "UNKNOWN_" + enumName
	synName := baseSyn
	for idx := 0; !s.canClaimSyntheticEnumValue(scope, synName, vset, isTopLevel); idx++ {
		synName = fmt.Sprintf("%s_%d", baseSyn, idx)
	}
	vset[synName] = true
	return &descriptorpb.EnumValueDescriptorProto{
		Name:   proto.String(synName),
		Number: proto.Int32(0),
	}
}

func (s *partialSanitizer) canClaimSyntheticEnumValue(
	scope protoreflect.FullName,
	synName string,
	vset map[string]bool,
	isTopLevel bool,
) bool {
	if vset[synName] {
		return false
	}
	synFN := descriptor.JoinFullName(scope, synName)
	if s.localNonEnumNames[synFN] || s.claimedKind[synFN] != 0 {
		return false
	}
	if isTopLevel && (s.regPkgs[synFN] || s.globalClaimed[synFN]) {
		return false
	}
	return s.canClaim(synFN, SymbolEnumValue)
}

func (s *partialSanitizer) liveMapEntryTargets(mdp *descriptorpb.DescriptorProto, msgFN protoreflect.FullName) map[string]bool {
	seenFld := make(map[string]bool, len(mdp.GetField()))
	out := make(map[string]bool)
	for _, fld := range mdp.GetField() {
		fn := fld.GetName()
		if fn == "" || seenFld[fn] {
			continue
		}
		if !s.wouldClaim(descriptor.JoinFullName(msgFN, fn), SymbolField) {
			continue
		}
		seenFld[fn] = true
		entryName := descriptor.MapEntryName(fn)
		if fld.GetTypeName() == "."+string(descriptor.JoinFullName(msgFN, entryName)) {
			out[entryName] = true
		}
	}
	return out
}

func (s *partialSanitizer) collectMessages(
	msgs []*descriptorpb.DescriptorProto,
	scope protoreflect.FullName,
	parentFeat *descriptorpb.FeatureSet,
	parentOldPath, parentNewPath []int32,
	msgFieldTag int32,
	liveMapEntries map[string]bool,
) []*descriptorpb.DescriptorProto {
	msgRemap := make([]int32, len(msgs))
	var kept []*descriptorpb.DescriptorProto
	for oldIdx, mdp := range msgs {
		if mdp.GetName() == "" {
			msgRemap[oldIdx] = -1
			continue
		}
		oldMsgPath := append(slices.Clone(parentOldPath), msgFieldTag, int32(oldIdx))
		if liveMapEntries != nil && mdp.GetOptions().GetMapEntry() && !liveMapEntries[mdp.GetName()] {
			isAuthored := s.origAnn != nil && !s.origAnn.MetaForPath(oldMsgPath).Node.IsZero()
			if !isAuthored {
				msgRemap[oldIdx] = -1
				continue
			}
		}
		fn := descriptor.JoinFullName(scope, mdp.GetName())
		if !s.canClaim(fn, SymbolMessage) {
			msgRemap[oldIdx] = -1
			continue
		}
		newIdx := int32(len(kept))
		msgRemap[oldIdx] = newIdx
		newMsgPath := append(slices.Clone(parentNewPath), msgFieldTag, newIdx)
		s.copyMeta(oldMsgPath, newMsgPath)
		s.msgPathMap[mdp] = partialMsgPaths{oldPath: oldMsgPath, newPath: newMsgPath}

		msgFeat := parentFeat
		if mdp.Options != nil {
			msgFeat = s.sanitizeFeatures(parentFeat, &mdp.Options.Features)
		}
		for erIdx, er := range mdp.GetExtensionRange() {
			s.copyMeta(
				append(slices.Clone(oldMsgPath), descriptor.PathMessageExtensionRange, int32(erIdx)),
				append(slices.Clone(newMsgPath), descriptor.PathMessageExtensionRange, int32(erIdx)),
			)
			if er.Options != nil {
				_ = s.sanitizeFeatures(msgFeat, &er.Options.Features)
			}
		}
		s.visKind[fn] = SymbolMessage
		s.knownMessageSets[fn] = mdp.GetOptions().GetMessageSetWireFormat()
		mdp.EnumType = s.sanitizeEnumList(mdp.GetEnumType(), fn, msgFeat, oldMsgPath, newMsgPath, descriptor.PathMessageEnumType, false)
		mdp.NestedType = s.collectMessages(mdp.GetNestedType(), fn, msgFeat, oldMsgPath, newMsgPath, descriptor.PathMessageNestedType, s.liveMapEntryTargets(mdp, fn))
		kept = append(kept, mdp)
	}
	s.setPathRemap(parentOldPath, msgFieldTag, msgRemap)
	return kept
}

func (s *partialSanitizer) collectServices() []partialKeptService {
	svcRemap := make([]int32, len(s.fdp.GetService()))
	var keptSvcEntries []partialKeptService
	for oldIdx, sdp := range s.fdp.GetService() {
		if sdp.GetName() == "" {
			svcRemap[oldIdx] = -1
			continue
		}
		svcFN := descriptor.JoinFullName(s.pkg, sdp.GetName())
		if !s.canClaim(svcFN, SymbolService) {
			svcRemap[oldIdx] = -1
			continue
		}
		newSvcIdx := int32(len(keptSvcEntries))
		svcRemap[oldIdx] = newSvcIdx
		oldSvcPath := []int32{descriptor.PathFileService, int32(oldIdx)}
		newSvcPath := []int32{descriptor.PathFileService, newSvcIdx}
		s.copyMeta(oldSvcPath, newSvcPath)
		svcFeat := s.fileResolvedFeat
		if sdp.Options != nil {
			svcFeat = s.sanitizeFeatures(s.fileResolvedFeat, &sdp.Options.Features)
		}
		s.visKind[svcFN] = SymbolService
		keptSvcEntries = append(keptSvcEntries, partialKeptService{
			sdp:        sdp,
			svcFN:      svcFN,
			oldSvcPath: oldSvcPath,
			newSvcPath: newSvcPath,
			svcFeat:    svcFeat,
		})
	}
	s.setPathRemap(nil, descriptor.PathFileService, svcRemap)
	return keptSvcEntries
}

func (s *partialSanitizer) isKnownMessage(raw string) bool {
	if !strings.HasPrefix(raw, ".") {
		return false
	}
	return s.visKind[protoreflect.FullName(raw[1:])] == SymbolMessage
}

func (s *partialSanitizer) isKnownEnum(raw string) bool {
	if !strings.HasPrefix(raw, ".") {
		return false
	}
	return s.visKind[protoreflect.FullName(raw[1:])] == SymbolEnum
}

func (s *partialSanitizer) isMessageSetExtendee(raw string) bool {
	if !strings.HasPrefix(raw, ".") {
		return false
	}
	fn := protoreflect.FullName(raw[1:])
	return s.visKind[fn] == SymbolMessage && s.knownMessageSets[fn]
}

func (s *partialSanitizer) allocSyntheticFieldNumber(used map[int32]bool) int32 {
	for s.nextSynNum > 0 && used[s.nextSynNum] {
		s.nextSynNum--
	}
	n := s.nextSynNum
	if n <= 0 {
		n = 1
	} else {
		s.nextSynNum--
	}
	used[n] = true
	return n
}

func (s *partialSanitizer) prescanExtensionNumbers() {
	s.prescanMessageExtensionNumbers(s.fdp.GetMessageType(), s.pkg)
	s.recordExtensionNumbers(s.fdp.GetExtension())
}

func (s *partialSanitizer) prescanMessageExtensionNumbers(msgs []*descriptorpb.DescriptorProto, scope protoreflect.FullName) {
	for _, mdp := range msgs {
		fn := descriptor.JoinFullName(scope, mdp.GetName())
		dotFN := "." + string(fn)
		for _, fld := range mdp.GetField() {
			if n := fld.GetNumber(); n > 0 && n <= maxNormalFieldNumber {
				used := s.extUsedNums[dotFN]
				if used == nil {
					used = make(map[int32]bool)
					s.extUsedNums[dotFN] = used
				}
				used[n] = true
			}
		}
		s.recordExtensionNumbers(mdp.GetExtension())
		s.prescanMessageExtensionNumbers(mdp.GetNestedType(), fn)
	}
}

func (s *partialSanitizer) recordExtensionNumbers(exts []*descriptorpb.FieldDescriptorProto) {
	for _, ext := range exts {
		if ext.GetName() == "" || !s.isKnownMessage(ext.GetExtendee()) {
			continue
		}
		maxNum := maxNormalFieldNumber
		if s.isMessageSetExtendee(ext.GetExtendee()) {
			maxNum = maxMessageSetExclusive - 1
		}
		if n := ext.GetNumber(); n > 0 && n <= maxNum {
			used := s.extUsedNums[ext.GetExtendee()]
			if used == nil {
				used = make(map[int32]bool)
				s.extUsedNums[ext.GetExtendee()] = used
			}
			used[n] = true
		}
	}
}

func (s *partialSanitizer) sanitizeField(
	fld *descriptorpb.FieldDescriptorProto,
	maxValidNum int32,
	used map[int32]bool,
	parentFeat *descriptorpb.FeatureSet,
	isExtension bool,
) {
	num := fld.GetNumber()
	if num <= 0 || num > maxValidNum {
		fld.Number = proto.Int32(s.allocSyntheticFieldNumber(used))
	} else if used != nil {
		used[num] = true
	}
	switch {
	case fld.Type == nil:
		tn := fld.GetTypeName()
		if s.isKnownMessage(tn) {
			fld.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
		} else if s.isKnownEnum(tn) {
			fld.Type = descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum()
		} else {
			fld.Type = descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum()
			fld.TypeName = nil
			fld.DefaultValue = nil
		}
	case fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE || fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP:
		if !s.isKnownMessage(fld.GetTypeName()) {
			fld.Type = descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum()
			fld.TypeName = nil
			fld.DefaultValue = nil
		}
	case fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_ENUM:
		if !s.isKnownEnum(fld.GetTypeName()) {
			fld.Type = descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum()
			fld.TypeName = nil
			fld.DefaultValue = nil
		}
	default:
		if fld.GetTypeName() != "" {
			fld.TypeName = nil
		}
	}

	// Sanitize field features (including edition.SynthesizeFieldFeatures),
	// preserving Pass-2-only `*Options.Features` pointers on wire without
	// resolving them as Pass-1 features.
	fldFeat := parentFeat
	isPass2Only := fld.Options != nil && fld.Options.Features != nil && s.pass2FeatPtrs[fld.Options.Features]
	if s.featRes != nil && s.ed.IsEditions() {
		if fld.Options != nil && fld.Options.Features != nil && !isPass2Only {
			if _, mErr := s.featRes.Merge(parentFeat, fld.Options.Features); mErr != nil {
				fld.Options.Features = nil
			}
		}
		var explicitFeat *descriptorpb.FeatureSet
		if !isPass2Only {
			explicitFeat = fld.GetOptions().GetFeatures()
		}
		synth := edition.SynthesizeFieldFeatures(s.ed, fld, explicitFeat)
		if merged, mErr := s.featRes.Merge(parentFeat, synth); mErr == nil {
			fldFeat = merged
		} else {
			if fld.Options != nil {
				if !isPass2Only {
					fld.Options.Features = nil
				}
				fld.Options.Packed = nil
			}
			fldFeat, _ = s.featRes.Merge(parentFeat, nil)
		}
	} else if fld.Options != nil && !isPass2Only {
		fld.Options.Features = nil
	}

	// Sanitize DefaultValue against descriptor.BuildFile presence, kind, and enum constraints.
	if fld.DefaultValue != nil {
		isRep := fld.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED
		isMsgOrGroup := fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE ||
			fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP
		hasPresence := !isRep && (isExtension || isMsgOrGroup || fld.OneofIndex != nil || fld.GetProto3Optional() ||
			(s.ed != edition.Proto3 && (!s.ed.IsEditions() || edition.HasExplicitPresence(fldFeat))))
		if isRep || isMsgOrGroup || s.ed == edition.Proto3 || !hasPresence {
			fld.DefaultValue = nil
		} else if fld.GetType() == descriptorpb.FieldDescriptorProto_TYPE_ENUM {
			enumFN := protoreflect.FullName(strings.TrimPrefix(fld.GetTypeName(), "."))
			if vset, ok := s.enumVals[enumFN]; ok && !vset[fld.GetDefaultValue()] {
				fld.DefaultValue = nil
			}
		}
	}
}

func (s *partialSanitizer) sanitizeExtensions(
	exts []*descriptorpb.FieldDescriptorProto,
	scope protoreflect.FullName,
	parentFeat *descriptorpb.FeatureSet,
	parentOldPath, parentNewPath []int32,
	extFieldTag int32,
) []*descriptorpb.FieldDescriptorProto {
	extRemap := make([]int32, len(exts))
	var kept []*descriptorpb.FieldDescriptorProto
	for oldIdx, ext := range exts {
		if ext.GetName() == "" || !s.isKnownMessage(ext.GetExtendee()) ||
			!s.canClaim(descriptor.JoinFullName(scope, ext.GetName()), SymbolExtension) {
			extRemap[oldIdx] = -1
			continue
		}
		newIdx := int32(len(kept))
		extRemap[oldIdx] = newIdx
		s.copyMeta(
			append(slices.Clone(parentOldPath), extFieldTag, int32(oldIdx)),
			append(slices.Clone(parentNewPath), extFieldTag, newIdx),
		)
		maxNum := maxNormalFieldNumber
		if s.isMessageSetExtendee(ext.GetExtendee()) {
			maxNum = maxMessageSetExclusive - 1
		}
		used := s.extUsedNums[ext.GetExtendee()]
		if used == nil {
			used = make(map[int32]bool)
			s.extUsedNums[ext.GetExtendee()] = used
		}
		s.sanitizeField(ext, maxNum, used, parentFeat, true)
		kept = append(kept, ext)
	}
	s.setPathRemap(parentOldPath, extFieldTag, extRemap)
	return kept
}

func (s *partialSanitizer) sanitizeMessageBody(
	mdp *descriptorpb.DescriptorProto,
	scope protoreflect.FullName,
	parentFeat *descriptorpb.FeatureSet,
) {
	msgFN := descriptor.JoinFullName(scope, mdp.GetName())
	mp := s.msgPathMap[mdp]
	msgFeat := parentFeat
	if mdp.Options != nil {
		msgFeat = s.sanitizeFeatures(parentFeat, &mdp.Options.Features)
	}
	keepField := make([]bool, len(mdp.GetField()))
	synOneofField := make(map[int]int)
	for oldIdx, fld := range mdp.GetField() {
		if fld.GetProto3Optional() && fld.OneofIndex != nil {
			oidx := int(fld.GetOneofIndex())
			if _, exists := synOneofField[oidx]; !exists {
				synOneofField[oidx] = oldIdx
			}
		}
		if fld.GetName() != "" && s.canClaim(descriptor.JoinFullName(msgFN, fld.GetName()), SymbolField) {
			keepField[oldIdx] = true
		}
	}

	oneofRemap := make([]int32, len(mdp.GetOneofDecl()))
	oneofFeat := make([]*descriptorpb.FeatureSet, len(mdp.GetOneofDecl()))
	var keptOneofs []*descriptorpb.OneofDescriptorProto
	for i, od := range mdp.GetOneofDecl() {
		if fldIdx, isSyn := synOneofField[i]; isSyn && !keepField[fldIdx] {
			oneofRemap[i] = -1
			continue
		}
		if od.GetName() == "" || !s.canClaim(descriptor.JoinFullName(msgFN, od.GetName()), SymbolOneof) {
			oneofRemap[i] = -1
			continue
		}
		newIdx := int32(len(keptOneofs))
		oneofRemap[i] = newIdx
		s.copyMeta(
			append(slices.Clone(mp.oldPath), descriptor.PathMessageOneofDecl, int32(i)),
			append(slices.Clone(mp.newPath), descriptor.PathMessageOneofDecl, newIdx),
		)
		of := msgFeat
		if od.Options != nil {
			of = s.sanitizeFeatures(msgFeat, &od.Options.Features)
		}
		oneofFeat[i] = of
		keptOneofs = append(keptOneofs, od)
	}
	s.setPathRemap(mp.oldPath, descriptor.PathMessageOneofDecl, oneofRemap)
	mdp.OneofDecl = keptOneofs

	usedNums := make(map[int32]bool, len(mdp.GetField()))
	for oldIdx, fld := range mdp.GetField() {
		if !keepField[oldIdx] {
			continue
		}
		if n := fld.GetNumber(); n > 0 && n <= maxNormalFieldNumber {
			usedNums[n] = true
		}
	}
	fldRemap := make([]int32, len(mdp.GetField()))
	var keptFields []*descriptorpb.FieldDescriptorProto
	for oldIdx, fld := range mdp.GetField() {
		if !keepField[oldIdx] {
			fldRemap[oldIdx] = -1
			continue
		}
		newIdx := int32(len(keptFields))
		fldRemap[oldIdx] = newIdx
		s.copyMeta(
			append(slices.Clone(mp.oldPath), descriptor.PathMessageField, int32(oldIdx)),
			append(slices.Clone(mp.newPath), descriptor.PathMessageField, newIdx),
		)
		fldParentFeat := msgFeat
		if fld.OneofIndex != nil {
			oidx := int(fld.GetOneofIndex())
			if oidx < 0 || oidx >= len(oneofRemap) || oneofRemap[oidx] < 0 {
				fld.OneofIndex = nil
				fld.Proto3Optional = nil
			} else {
				fldParentFeat = oneofFeat[oidx]
				fld.OneofIndex = proto.Int32(oneofRemap[oidx])
			}
		}
		s.sanitizeField(fld, maxNormalFieldNumber, usedNums, fldParentFeat, false)
		keptFields = append(keptFields, fld)
	}
	s.setPathRemap(mp.oldPath, descriptor.PathMessageField, fldRemap)
	mdp.Field = keptFields

	// Clear explicit or broken `map_entry = true` when structural or key/value kind invariants fail.
	if mdp.GetOptions().GetMapEntry() && !isValidMapEntryFields(keptFields) {
		mdp.Options.MapEntry = nil
	}

	mdp.Extension = s.sanitizeExtensions(mdp.GetExtension(), msgFN, msgFeat, mp.oldPath, mp.newPath, descriptor.PathMessageExtension)
	for _, nmdp := range mdp.GetNestedType() {
		s.sanitizeMessageBody(nmdp, msgFN, msgFeat)
	}
}

func isValidMapEntryFields(keptFields []*descriptorpb.FieldDescriptorProto) bool {
	if len(keptFields) != 2 {
		return false
	}
	var hasKey1, hasVal2 bool
	for _, fld := range keptFields {
		if fld.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED {
			return false
		}
		if fld.GetNumber() == 1 && fld.Type != nil && descriptor.IsValidMapKeyKind(protoreflect.Kind(fld.GetType())) {
			hasKey1 = true
		} else if fld.GetNumber() == 2 && fld.Type != nil && fld.GetType() != descriptorpb.FieldDescriptorProto_TYPE_GROUP {
			hasVal2 = true
		}
	}
	return hasKey1 && hasVal2
}

func (s *partialSanitizer) sanitizeServiceMethods(keptSvcEntries []partialKeptService) []*descriptorpb.ServiceDescriptorProto {
	keptSvcs := make([]*descriptorpb.ServiceDescriptorProto, 0, len(keptSvcEntries))
	for _, se := range keptSvcEntries {
		methRemap := make([]int32, len(se.sdp.GetMethod()))
		var kept []*descriptorpb.MethodDescriptorProto
		for mOldIdx, m := range se.sdp.GetMethod() {
			if m.GetName() != "" && s.isKnownMessage(m.GetInputType()) && s.isKnownMessage(m.GetOutputType()) &&
				s.canClaim(descriptor.JoinFullName(se.svcFN, m.GetName()), SymbolMethod) {
				mNewIdx := int32(len(kept))
				methRemap[mOldIdx] = mNewIdx
				s.copyMeta(
					append(slices.Clone(se.oldSvcPath), descriptor.PathServiceMethod, int32(mOldIdx)),
					append(slices.Clone(se.newSvcPath), descriptor.PathServiceMethod, mNewIdx),
				)
				if m.Options != nil {
					_ = s.sanitizeFeatures(se.svcFeat, &m.Options.Features)
				}
				kept = append(kept, m)
			} else {
				methRemap[mOldIdx] = -1
			}
		}
		s.setPathRemap(se.oldSvcPath, descriptor.PathServiceMethod, methRemap)
		se.sdp.Method = kept
		keptSvcs = append(keptSvcs, se.sdp)
	}
	return keptSvcs
}
