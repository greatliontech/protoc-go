package compile

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

const (
	maxNormalFieldNumber       int32 = 536870911  // (1 << 29) - 1
	maxNormalRangeExclusive    int32 = 536870912  // maxNormalFieldNumber + 1
	maxMessageSetExclusive     int32 = 2147483647 // math.MaxInt32
	reservedImplRangeStart     int32 = 19000
	reservedImplRangeEnd       int32 = 19999
	maxFieldsPerMessage        int   = 65535
	maxReservedNameBytes       int   = 65535
	maxEnumValueFullNameBytes  int   = 65535
	maxNestedMessageDeclLevels int   = 31
)

func isAllowedMapKeyScalar(sc syntax.ScalarType) bool {
	switch sc {
	case syntax.ScalarInt32, syntax.ScalarInt64, syntax.ScalarUint32, syntax.ScalarUint64,
		syntax.ScalarSint32, syntax.ScalarSint64, syntax.ScalarFixed32, syntax.ScalarFixed64,
		syntax.ScalarSfixed32, syntax.ScalarSfixed64, syntax.ScalarBool, syntax.ScalarString:
		return true
	default:
		return false
	}
}

func isDescriptorOptionExtendee(fn protoreflect.FullName) bool {
	switch fn {
	case "google.protobuf.FileOptions",
		"google.protobuf.MessageOptions",
		"google.protobuf.FieldOptions",
		"google.protobuf.OneofOptions",
		"google.protobuf.EnumOptions",
		"google.protobuf.EnumValueOptions",
		"google.protobuf.ServiceOptions",
		"google.protobuf.MethodOptions",
		"google.protobuf.ExtensionRangeOptions":
		return true
	default:
		return false
	}
}

type rawOptionEntry struct {
	proto         *descriptorpb.UninterpretedOption
	uninterpIndex int
	nameView      syntax.OptionName
	valueElem     cst.Element
	msgLiteral    syntax.MessageLiteral
	hasMsgLiteral bool
}

type optionSite struct {
	optionsMsg  proto.Message
	optionsPath []int32
	relativeTo  protoreflect.FullName
	targetType  descriptorpb.FieldOptions_OptionTargetType
	isMapEntry  bool
	entries     []rawOptionEntry
}

type loweredField struct {
	proto            *descriptorpb.FieldDescriptorProto
	fullName         protoreflect.FullName
	lookupAnchor     protoreflect.FullName
	containingMsg    *loweredMessage
	extendeeMsg      *loweredMessage
	isExtension      bool
	isGroup          bool
	isMap            bool
	isMapEntryPart   bool
	hasExplicitOpt   bool
	inRealOneof      bool
	hasValidTag      bool
	typeRefSpan      span.Span
	extendeeSpan     span.Span
	tagSpan          span.Span
	nameSpan         span.Span
	defaultElem      cst.Element
	hasDefaultElem   bool
	defaultSpan      span.Span
	hasCustomJSON    bool
	jsonSpan         span.Span
	resolvedMsg      *loweredMessage
	resolvedEnum     *loweredEnum
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
}

type loweredEnumValue struct {
	proto            *descriptorpb.EnumValueDescriptorProto
	fullName         protoreflect.FullName
	span             span.Span
	nameSpan         span.Span
	numSpan          span.Span
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
}

type loweredEnum struct {
	file             *loweredFile
	proto            *descriptorpb.EnumDescriptorProto
	fullName         protoreflect.FullName
	containingMsg    *loweredMessage
	span             span.Span
	nameSpan         span.Span
	values           []*loweredEnumValue
	resRangeSpans    []span.Span
	resRangeValid    []bool
	resNameSpans     []span.Span
	explicitAliasOn  bool
	effectiveVis     descriptorpb.SymbolVisibility
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
}

type loweredExtRange struct {
	proto            *descriptorpb.DescriptorProto_ExtensionRange
	span             span.Span
	isMax            bool
	validSyntax      bool
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
}

type loweredMessage struct {
	file             *loweredFile
	proto            *descriptorpb.DescriptorProto
	fullName         protoreflect.FullName
	parentMsg        *loweredMessage
	isSyntheticMap   bool
	isGroup          bool
	isMessageSetHint bool
	span             span.Span
	nameSpan         span.Span
	fields           []*loweredField
	nestedMsgs       []*loweredMessage
	nestedEnums      []*loweredEnum
	extRanges        []*loweredExtRange
	resRangeSpans    []span.Span
	resRangeIsMax    []bool
	resRangeValid    []bool
	resNameSpans     []span.Span
	oneofNameSpans   []span.Span
	realOneofCount   int
	effectiveVis     descriptorpb.SymbolVisibility
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
	oneofAuthored    []*descriptorpb.FeatureSet
	oneofResolved    []*descriptorpb.FeatureSet
}

type loweredMethod struct {
	proto            *descriptorpb.MethodDescriptorProto
	fullName         protoreflect.FullName
	lookupAnchor     protoreflect.FullName
	span             span.Span
	nameSpan         span.Span
	inSpan           span.Span
	outSpan          span.Span
	resolvedIn       *loweredMessage
	resolvedOut      *loweredMessage
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
}

type loweredService struct {
	file             *loweredFile
	proto            *descriptorpb.ServiceDescriptorProto
	fullName         protoreflect.FullName
	span             span.Span
	nameSpan         span.Span
	methods          []*loweredMethod
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
}

type loweredFile struct {
	lf               *loadedFile
	ed               edition.Edition
	pkg              protoreflect.FullName
	pkgSpan          span.Span
	importSpans      map[string]span.Span
	fdp              *descriptorpb.FileDescriptorProto
	ann              *descriptor.SourceAnnotations
	enums            []*loweredEnum
	messages         []*loweredMessage // top-level messages (including top-level extend groups)
	allMessages      []*loweredMessage
	allEnums         []*loweredEnum
	allFields        []*loweredField
	extensions       []*loweredField // top-level + nested extensions
	services         []*loweredService
	optionSites      []*optionSite
	interpretedPaths map[string][]int32
	authoredFeatures *descriptorpb.FeatureSet
	resolvedFeatures *descriptorpb.FeatureSet
	hadError         bool
	fromCanonicalWKT bool
	prebuiltHadSCI   bool
	builtExact       bool
	wktExtNums       []wktExtNumEntry
}

type lowerConfig struct {
	includeStd          bool
	includeSourceInfo   bool
	strictUnusedImports bool
	allowUnstable       bool
	resilient           bool
	descriptors         *descriptor.Set
}

type compilerState struct {
	closure           *closure
	syms              *SymbolTable
	bag               *diag.Bag
	cfg               lowerConfig
	fileHadLoadError  map[string]bool
	filesByPath       map[string]*loweredFile
	filesOrder        []*loweredFile
	msgsByFull        map[protoreflect.FullName]*loweredMessage
	enumsByFull       map[protoreflect.FullName]*loweredEnum
	schemaProtoReg    *protoregistry.Files
	builtFiles        map[string]*descriptor.File
	msgsDescByFull    map[protoreflect.FullName]protoreflect.MessageDescriptor
	enumsDescByFull   map[protoreflect.FullName]protoreflect.EnumDescriptor
	extsDescByFull    map[protoreflect.FullName]protoreflect.ExtensionDescriptor
	extTypesByFull    map[protoreflect.FullName]protoreflect.ExtensionType
	extsDescByMsgNum  map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionDescriptor
	customFeatureExts []protoreflect.ExtensionDescriptor
}

func newCompilerState(closure *closure, cfg lowerConfig, initDiags []diag.Diagnostic) *compilerState {
	bag := &diag.Bag{}
	bag.AddAll(initDiags...)
	loadErrs := make(map[string]bool)
	for _, d := range initDiags {
		if d.Severity == diag.SeverityError && d.File != "" {
			loadErrs[d.File] = true
		}
	}
	return &compilerState{
		closure:          closure,
		syms:             newSymbolTable(),
		bag:              bag,
		cfg:              cfg,
		fileHadLoadError: loadErrs,
		filesByPath:      make(map[string]*loweredFile, len(closure.Order)),
		msgsByFull:       make(map[protoreflect.FullName]*loweredMessage),
		enumsByFull:      make(map[protoreflect.FullName]*loweredEnum),
		schemaProtoReg:   new(protoregistry.Files),
		builtFiles:       make(map[string]*descriptor.File, len(closure.Order)),
		msgsDescByFull:   make(map[protoreflect.FullName]protoreflect.MessageDescriptor),
		enumsDescByFull:  make(map[protoreflect.FullName]protoreflect.EnumDescriptor),
		extsDescByFull:   make(map[protoreflect.FullName]protoreflect.ExtensionDescriptor),
		extTypesByFull:   make(map[protoreflect.FullName]protoreflect.ExtensionType),
		extsDescByMsgNum: make(map[protoreflect.FullName]map[protoreflect.FieldNumber]protoreflect.ExtensionDescriptor),
	}
}

func (cs *compilerState) lowerAndLinkAll() {
	// Pass A: Lower AST into FileDescriptorProto skeletons & register all symbols.
	for _, lf := range cs.closure.Order {
		var low *loweredFile
		if lf.Prebuilt != nil {
			low = cs.adoptPrebuiltDescriptorFile(lf)
		} else if lf.fromCanonicalWKT {
			low = cs.adoptCanonicalWKTFile(lf)
		} else {
			low = cs.lowerOneFile(lf)
		}
		cs.filesByPath[lf.Path] = low
		cs.filesOrder = append(cs.filesOrder, low)
	}

	// Pass B: Cross-link field types, extendees, map entries, RPC types, and
	// validate structural numbers/ranges/defaults across all lowered files.
	for _, low := range cs.filesOrder {
		if low.fromCanonicalWKT {
			cs.registerCanonicalWKTExtensions(low)
			continue
		}
		cs.crossLinkAndValidateStructure(low)
	}
}

func (cs *compilerState) registerCanonicalWKTExtensions(low *loweredFile) {
	for _, en := range low.wktExtNums {
		if prev := cs.syms.registerExtensionNumber(en.extendee, en.num, en.sym); prev != nil && en.sym != nil {
			msg := fmt.Sprintf(
				"Extension number %d has already been used in %q by extension %q defined in %s.",
				en.num, en.extendee, prev.FullName, prev.File,
			)
			lbl := diag.Label{File: prev.File, Span: prev.NameSpan, Message: "previous extension here"}
			if prev.File == low.lf.Path {
				cs.addError(low, en.tagSpan, CodeExtensionDuplicate, msg, lbl)
			} else {
				cs.addWarning(low, en.tagSpan, CodeExtensionDuplicate, msg, lbl)
			}
		}
	}
}

func (cs *compilerState) lowerAllBootstrap() {
	for _, lf := range cs.closure.Order {
		low := cs.lowerOneFile(lf)
		cs.filesByPath[lf.Path] = low
		cs.filesOrder = append(cs.filesOrder, low)
	}
	for _, low := range cs.filesOrder {
		cs.crossLinkAndValidateStructure(low)
	}
}

func (cs *compilerState) addError(low *loweredFile, sp span.Span, code diag.Code, msg string, labels ...diag.Label) {
	if low != nil {
		low.hadError = true
	}
	file := ""
	if low != nil {
		file = low.lf.Path
	}
	cs.bag.Add(diag.Diagnostic{
		Severity: diag.SeverityError,
		Code:     code,
		File:     file,
		Span:     sp,
		Message:  msg,
		Labels:   labels,
	})
}

func (cs *compilerState) addWarning(low *loweredFile, sp span.Span, code diag.Code, msg string, labels ...diag.Label) {
	file := ""
	if low != nil {
		file = low.lf.Path
	}
	cs.bag.Add(diag.Diagnostic{
		Severity: diag.SeverityWarning,
		Code:     code,
		File:     file,
		Span:     sp,
		Message:  msg,
		Labels:   labels,
	})
}

func (cs *compilerState) lowerOneFile(lf *loadedFile) *loweredFile {
	fv := lf.Tree.View()
	ed := edition.FromSyntaxMode(lf.Tree.Mode())
	var headerSpan span.Span
	if synDecl, ok := fv.Syntax(); ok {
		headerSpan = synDecl.Node().Span()
	} else if edDecl, ok := fv.Edition(); ok {
		headerSpan = edDecl.Node().Span()
		if val, vOK := edDecl.Unquoted(); vOK {
			if parsedEd, err := edition.ParseEditionHeader(val); err == nil {
				ed = parsedEd
			}
		}
	}

	low := &loweredFile{
		lf:          lf,
		ed:          ed,
		importSpans: make(map[string]span.Span, len(lf.Dependencies)+len(lf.OptionDependencies)),
		ann: &descriptor.SourceAnnotations{
			FileMeta: descriptor.SourceMeta{
				Span: fv.Node().Span(),
				Node: fv.Node(),
			},
		},
		hadError: lf.Tree.HasProtoErrors() || cs.fileHadLoadError[lf.Path],
	}
	for impDecl := range fv.Imports() {
		if p, ok := impDecl.UnquotedPath(); ok {
			if _, exists := low.importSpans[p]; !exists {
				low.importSpans[p] = impDecl.Node().Span()
			}
		}
	}

	if ed != edition.Unknown {
		if err := edition.CheckSupported(ed, edition.AdmissionOptions{AllowUnstable: cs.cfg.allowUnstable}); err != nil {
			cs.addError(low, headerSpan, CodeEditionUnsupported, err.Error())
		}
	}

	synStr, edProto := ed.DescriptorSyntaxAndEdition()
	fdp := &descriptorpb.FileDescriptorProto{
		Name:             proto.String(lf.Path),
		Syntax:           synStr,
		Edition:          edProto,
		Dependency:       slices.Clone(lf.Dependencies),
		PublicDependency: slices.Clone(lf.PublicIndices),
		WeakDependency:   slices.Clone(lf.WeakIndices),
		OptionDependency: slices.Clone(lf.OptionDependencies),
	}
	low.fdp = fdp

	if ed >= edition.Edition2024 && len(lf.WeakIndices) > 0 && !lf.Tree.HasProtoErrors() {
		cs.addError(low, headerSpan, CodeEditionUnsupported, "weak imports are not allowed in edition 2024 and above.")
	}
	if ed < edition.Edition2024 && len(lf.OptionDependencies) > 0 && !lf.Tree.HasProtoErrors() {
		cs.addError(low, headerSpan, CodeEditionUnsupported, "option imports are only allowed in edition 2024 and above.")
	}

	for pkgDecl := range fv.Packages() {
		if fdp.Package == nil {
			if q, ok := pkgDecl.Name(); ok {
				rawPkg := q.Text()
				cleanPkg := sanitizePackageText(rawPkg)
				if cleanPkg != "" {
					fdp.Package = proto.String(cleanPkg)
					low.pkg = protoreflect.FullName(cleanPkg)
					low.pkgSpan = q.Node().Span()
				}
				regTarget := rawPkg
				if lf.Tree.HasProtoErrors() {
					// On incomplete in-editor `package foo.`, syntax.Parse already
					// reported the missing segment; register the valid prefix cleanly.
					regTarget = cleanPkg
				}
				if regTarget != "" {
					if !cs.syms.registerPackage(lf.Path, regTarget, q.Node().Span(), cs.bag) {
						low.hadError = true
					}
				}
			}
		}
	}

	fileRelTo := scopeAnchor(low.pkg, "")
	var fileOptSite *optionSite

	for ch := range fv.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			if fdp.Options == nil {
				fdp.Options = &descriptorpb.FileOptions{}
				fileOptSite = &optionSite{
					optionsMsg:  fdp.Options,
					optionsPath: []int32{descriptor.PathFileOptions},
					relativeTo:  fileRelTo,
					targetType:  descriptorpb.FieldOptions_TARGET_TYPE_FILE,
				}
				low.optionSites = append(low.optionSites, fileOptSite)
			}
			cs.appendOptionDecl(low, fileOptSite, &fdp.Options.UninterpretedOption, od)

		case cst.KindEnumDecl:
			edView, _ := syntax.CastEnumDecl(ch)
			idx := int32(len(fdp.EnumType))
			le := cs.lowerEnum(low, edView, nil, low.pkg, []int32{descriptor.PathFileEnumType, idx})
			fdp.EnumType = append(fdp.EnumType, le.proto)
			low.enums = append(low.enums, le)

		case cst.KindMessageDecl:
			mdView, _ := syntax.CastMessageDecl(ch)
			idx := int32(len(fdp.MessageType))
			lm := cs.lowerMessage(low, mdView, nil, low.pkg, []int32{descriptor.PathFileMessageType, idx}, 1)
			fdp.MessageType = append(fdp.MessageType, lm.proto)
			low.messages = append(low.messages, lm)

		case cst.KindExtendDecl:
			xdView, _ := syntax.CastExtendDecl(ch)
			cs.lowerExtendBlock(
				low,
				xdView,
				nil,
				low.pkg,
				&fdp.Extension,
				&fdp.MessageType,
				[]int32{descriptor.PathFileExtension},
				[]int32{descriptor.PathFileMessageType},
				0,
			)

		case cst.KindServiceDecl:
			sdView, _ := syntax.CastServiceDecl(ch)
			idx := int32(len(fdp.Service))
			ls := cs.lowerService(low, sdView, []int32{descriptor.PathFileService, idx})
			fdp.Service = append(fdp.Service, ls.proto)
			low.services = append(low.services, ls)
		}
	}

	if low.hadError {
		for _, lm := range low.messages {
			cs.detectMapConflicts(low, lm)
		}
	}

	return low
}

func sanitizePackageText(raw string) string {
	var valid []string
	for _, seg := range strings.Split(raw, ".") {
		if token.IsIdent(seg) {
			valid = append(valid, seg)
		}
	}
	return strings.Join(valid, ".")
}

func (cs *compilerState) checkMessageDepth(low *loweredFile, sp span.Span, depth int) bool {
	if depth > maxNestedMessageDeclLevels {
		if !low.lf.Tree.HasProtoErrors() {
			cs.addError(low, sp, CodeFieldCountLimit, "Reached maximum recursion limit for nested messages.")
		} else {
			low.hadError = true
		}
		return false
	}
	return true
}

func (cs *compilerState) lowerEnum(
	low *loweredFile,
	edView syntax.EnumDecl,
	parentMsg *loweredMessage,
	scope protoreflect.FullName,
	srcPath []int32,
) *loweredEnum {
	nameTok, hasName := edView.NameToken()
	name := ""
	nameSpan := edView.Node().Span()
	if hasName {
		name = nameTok.Text()
		nameSpan = nameTok.Span()
	}
	fullName := joinFullName(scope, name)

	edp := &descriptorpb.EnumDescriptorProto{
		Name: proto.String(name),
	}
	switch edView.Visibility() {
	case syntax.VisibilityExport:
		edp.Visibility = descriptorpb.SymbolVisibility_VISIBILITY_EXPORT.Enum()
	case syntax.VisibilityLocal:
		edp.Visibility = descriptorpb.SymbolVisibility_VISIBILITY_LOCAL.Enum()
	}

	le := &loweredEnum{
		file:          low,
		proto:         edp,
		fullName:      fullName,
		containingMsg: parentMsg,
		span:          edView.Node().Span(),
		nameSpan:      nameSpan,
	}
	low.allEnums = append(low.allEnums, le)
	low.ann.RecordMeta(srcPath, descriptor.SourceMeta{
		Span:     le.span,
		NameSpan: le.nameSpan,
		Node:     edView.Node(),
	})

	if name != "" {
		if !cs.syms.register(&Symbol{
			FullName: fullName,
			Name:     name,
			Parent:   scope,
			Kind:     SymbolEnum,
			File:     low.lf.Path,
			Span:     le.span,
			NameSpan: le.nameSpan,
		}, cs.bag) {
			low.hadError = true
		} else {
			cs.enumsByFull[fullName] = le
		}
	}

	enumAnchor := scopeAnchor(scope, name)
	var enumOptSite *optionSite
	for ch := range edView.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			if edp.Options == nil {
				edp.Options = &descriptorpb.EnumOptions{}
				enumOptSite = &optionSite{
					optionsMsg:  edp.Options,
					optionsPath: append(slices.Clone(srcPath), descriptor.PathEnumOptions),
					relativeTo:  enumAnchor,
					targetType:  descriptorpb.FieldOptions_TARGET_TYPE_ENUM,
				}
				low.optionSites = append(low.optionSites, enumOptSite)
			}
			if oname, ok := od.Name(); ok && oname.Canonical() == "allow_alias" {
				if valEl, vOK := od.ValueElement(); vOK {
					if tok, tOK := valEl.AsToken(); tOK && tok.Kind() == token.KindIdent && tok.Text() == "true" {
						le.explicitAliasOn = true
						edp.Options.AllowAlias = proto.Bool(true)
					}
				}
			}
			cs.appendOptionDecl(low, enumOptSite, &edp.Options.UninterpretedOption, od)

		case cst.KindEnumValueDecl:
			evView, _ := syntax.CastEnumValueDecl(ch)
			vIdx := int32(len(edp.Value))
			vPath := append(slices.Clone(srcPath), descriptor.PathEnumValue, vIdx)
			lev := cs.lowerEnumValue(low, le, evView, scope, vPath)
			edp.Value = append(edp.Value, lev.proto)
			le.values = append(le.values, lev)

		case cst.KindReservedDecl:
			rd, _ := syntax.CastReservedDecl(ch)
			cs.lowerEnumReserved(low, le, rd)
		}
	}

	return le
}

func (cs *compilerState) lowerEnumValue(
	low *loweredFile,
	le *loweredEnum,
	evView syntax.EnumValueDecl,
	siblingScope protoreflect.FullName,
	srcPath []int32,
) *loweredEnumValue {
	vName := ""
	vNameSpan := evView.Node().Span()
	if nm, ok := evView.NameToken(); ok {
		vName = nm.Text()
		vNameSpan = nm.Span()
	}
	var num int32
	numSpan := vNameSpan
	if el, ok := evView.NumberElement(); ok {
		numSpan = el.Span()
		if parsed, pOK := parseSignedInt32Element(el); pOK {
			num = parsed
		}
	}

	vdp := &descriptorpb.EnumValueDescriptorProto{
		Name:   proto.String(vName),
		Number: proto.Int32(num),
	}
	vFullName := joinFullName(siblingScope, vName)
	if len(vFullName) > maxEnumValueFullNameBytes {
		cs.addError(low, vNameSpan, CodeReservedNameInvalid, "Enum value full name exceeds maximum length of 65535 bytes.")
	}

	lev := &loweredEnumValue{
		proto:    vdp,
		fullName: vFullName,
		span:     evView.Node().Span(),
		nameSpan: vNameSpan,
		numSpan:  numSpan,
	}
	low.ann.RecordMeta(srcPath, descriptor.SourceMeta{
		Span:     lev.span,
		NameSpan: lev.nameSpan,
		Node:     evView.Node(),
	})

	if vName != "" {
		if !cs.syms.register(&Symbol{
			FullName:   vFullName,
			Name:       vName,
			Parent:     siblingScope,
			EnumParent: le.fullName,
			Kind:       SymbolEnumValue,
			File:       low.lf.Path,
			Span:       lev.span,
			NameSpan:   lev.nameSpan,
		}, cs.bag) {
			low.hadError = true
		}
	}

	if copts, ok := evView.Options(); ok {
		vdp.Options = &descriptorpb.EnumValueOptions{}
		site := &optionSite{
			optionsMsg:  vdp.Options,
			optionsPath: append(slices.Clone(srcPath), descriptor.PathEnumValueOptions),
			relativeTo:  scopeAnchor(siblingScope, vName),
			targetType:  descriptorpb.FieldOptions_TARGET_TYPE_ENUM_ENTRY,
		}
		low.optionSites = append(low.optionSites, site)
		cs.appendCompactOptions(low, site, &vdp.Options.UninterpretedOption, copts, nil, nil)
		if len(vdp.Options.UninterpretedOption) == 0 {
			vdp.Options = nil
			low.optionSites = low.optionSites[:len(low.optionSites)-1]
		}
	}
	return lev
}

func (cs *compilerState) lowerMessage(
	low *loweredFile,
	mdView syntax.MessageDecl,
	parentMsg *loweredMessage,
	scope protoreflect.FullName,
	srcPath []int32,
	depth int,
) *loweredMessage {
	name := ""
	nameSpan := mdView.Node().Span()
	if nm, ok := mdView.NameToken(); ok {
		name = nm.Text()
		nameSpan = nm.Span()
	}
	fullName := joinFullName(scope, name)

	mdp := &descriptorpb.DescriptorProto{
		Name: proto.String(name),
	}
	switch mdView.Visibility() {
	case syntax.VisibilityExport:
		mdp.Visibility = descriptorpb.SymbolVisibility_VISIBILITY_EXPORT.Enum()
	case syntax.VisibilityLocal:
		mdp.Visibility = descriptorpb.SymbolVisibility_VISIBILITY_LOCAL.Enum()
	}

	lm := &loweredMessage{
		file:      low,
		proto:     mdp,
		fullName:  fullName,
		parentMsg: parentMsg,
		span:      mdView.Node().Span(),
		nameSpan:  nameSpan,
	}
	low.allMessages = append(low.allMessages, lm)
	low.ann.RecordMeta(srcPath, descriptor.SourceMeta{
		Span:     lm.span,
		NameSpan: lm.nameSpan,
		Node:     mdView.Node(),
	})

	withinDepth := cs.checkMessageDepth(low, nameSpan, depth)

	if name != "" {
		if !cs.syms.register(&Symbol{
			FullName: fullName,
			Name:     name,
			Parent:   scope,
			Kind:     SymbolMessage,
			File:     low.lf.Path,
			Span:     lm.span,
			NameSpan: lm.nameSpan,
		}, cs.bag) {
			low.hadError = true
		} else {
			cs.msgsByFull[fullName] = lm
		}
	}

	if withinDepth {
		cs.lowerMessageBody(low, lm, mdView.Node(), srcPath, depth, scopeAnchor(scope, name))
	}
	return lm
}

type proto3OptPending struct {
	fld *loweredField
}

func (cs *compilerState) lowerMessageBody(
	low *loweredFile,
	lm *loweredMessage,
	bodyNode cst.Node,
	srcPath []int32,
	depth int,
	msgAnchor protoreflect.FullName,
) {
	mdp := lm.proto
	var msgOptSite *optionSite
	var proto3Optionals []proto3OptPending

	for ch := range bodyNode.ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			if mdp.Options == nil {
				mdp.Options = &descriptorpb.MessageOptions{}
				msgOptSite = &optionSite{
					optionsMsg:  mdp.Options,
					optionsPath: append(slices.Clone(srcPath), descriptor.PathMessageOptions),
					relativeTo:  msgAnchor,
					targetType:  descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
				}
				low.optionSites = append(low.optionSites, msgOptSite)
			}
			if oname, ok := od.Name(); ok && oname.Canonical() == "message_set_wire_format" {
				if valEl, vOK := od.ValueElement(); vOK {
					if tok, tOK := valEl.AsToken(); tOK && tok.Kind() == token.KindIdent && tok.Text() == "true" {
						lm.isMessageSetHint = true
						mdp.Options.MessageSetWireFormat = proto.Bool(true)
					}
				}
			}
			cs.appendOptionDecl(low, msgOptSite, &mdp.Options.UninterpretedOption, od)

		case cst.KindFieldDecl:
			fdView, _ := syntax.CastFieldDecl(ch)
			fIdx := int32(len(mdp.Field))
			fPath := append(slices.Clone(srcPath), descriptor.PathMessageField, fIdx)
			lf := cs.lowerRegularOrMapField(low, lm, fdView, nil, fPath, srcPath, depth)
			mdp.Field = append(mdp.Field, lf.proto)
			lm.fields = append(lm.fields, lf)
			low.allFields = append(low.allFields, lf)
			if low.ed == edition.Proto3 && lf.hasExplicitOpt && !lf.isMap && !lf.inRealOneof {
				proto3Optionals = append(proto3Optionals, proto3OptPending{fld: lf})
			}

		case cst.KindGroupDecl:
			gdView, _ := syntax.CastGroupDecl(ch)
			fIdx := int32(len(mdp.Field))
			mIdx := int32(len(mdp.NestedType))
			fPath := append(slices.Clone(srcPath), descriptor.PathMessageField, fIdx)
			mPath := append(slices.Clone(srcPath), descriptor.PathMessageNestedType, mIdx)
			gf, gm := cs.lowerGroup(low, gdView, lm, lm.fullName, nil, false, fPath, mPath, depth+1)
			mdp.Field = append(mdp.Field, gf.proto)
			mdp.NestedType = append(mdp.NestedType, gm.proto)
			lm.fields = append(lm.fields, gf)
			lm.nestedMsgs = append(lm.nestedMsgs, gm)
			low.allFields = append(low.allFields, gf)

		case cst.KindOneofDecl:
			odView, _ := syntax.CastOneofDecl(ch)
			cs.lowerOneof(low, lm, odView, srcPath, depth)

		case cst.KindMessageDecl:
			nmdView, _ := syntax.CastMessageDecl(ch)
			nIdx := int32(len(mdp.NestedType))
			nPath := append(slices.Clone(srcPath), descriptor.PathMessageNestedType, nIdx)
			nm := cs.lowerMessage(low, nmdView, lm, lm.fullName, nPath, depth+1)
			mdp.NestedType = append(mdp.NestedType, nm.proto)
			lm.nestedMsgs = append(lm.nestedMsgs, nm)

		case cst.KindEnumDecl:
			nedView, _ := syntax.CastEnumDecl(ch)
			eIdx := int32(len(mdp.EnumType))
			ePath := append(slices.Clone(srcPath), descriptor.PathMessageEnumType, eIdx)
			ne := cs.lowerEnum(low, nedView, lm, lm.fullName, ePath)
			mdp.EnumType = append(mdp.EnumType, ne.proto)
			lm.nestedEnums = append(lm.nestedEnums, ne)

		case cst.KindExtendDecl:
			xdView, _ := syntax.CastExtendDecl(ch)
			cs.lowerExtendBlock(
				low,
				xdView,
				lm,
				lm.fullName,
				&mdp.Extension,
				&mdp.NestedType,
				append(slices.Clone(srcPath), descriptor.PathMessageExtension),
				append(slices.Clone(srcPath), descriptor.PathMessageNestedType),
				depth,
			)

		case cst.KindExtensionsDecl:
			xdView, _ := syntax.CastExtensionsDecl(ch)
			cs.lowerExtensionsDecl(low, lm, xdView, srcPath, msgAnchor)

		case cst.KindReservedDecl:
			rdView, _ := syntax.CastReservedDecl(ch)
			cs.lowerMessageReserved(low, lm, rdView)
		}
	}

	lm.realOneofCount = len(mdp.OneofDecl)

	// Synthesize trailing oneofs for proto3_optional fields after all real oneofs,
	// avoiding leading "__" and disambiguating collisions with "X" prefixes.
	if len(proto3Optionals) > 0 {
		usedNames := make(map[string]bool, len(mdp.Field)+len(mdp.OneofDecl)+len(proto3Optionals))
		for _, fld := range mdp.Field {
			usedNames[fld.GetName()] = true
		}
		for _, od := range mdp.OneofDecl {
			usedNames[od.GetName()] = true
		}
		for _, p3 := range proto3Optionals {
			synName := p3.fld.proto.GetName()
			if synName == "" || synName[0] != '_' {
				synName = "_" + synName
			}
			for usedNames[synName] {
				synName = "X" + synName
			}
			usedNames[synName] = true

			synIdx := int32(len(mdp.OneofDecl))
			mdp.OneofDecl = append(mdp.OneofDecl, &descriptorpb.OneofDescriptorProto{
				Name: proto.String(synName),
			})
			p3.fld.proto.Proto3Optional = proto.Bool(true)
			p3.fld.proto.OneofIndex = proto.Int32(synIdx)

			synFull := joinFullName(lm.fullName, synName)
			if !cs.syms.register(&Symbol{
				FullName: synFull,
				Name:     synName,
				Parent:   lm.fullName,
				Kind:     SymbolOneof,
				File:     low.lf.Path,
				Span:     p3.fld.nameSpan,
				NameSpan: p3.fld.nameSpan,
			}, cs.bag) {
				low.hadError = true
			}
		}
	}

	// Adjust any `1 to max` message reserved/extension range upper bounds if `message_set_wire_format = true` appeared after them!
	if lm.isMessageSetHint {
		for i, rr := range mdp.ReservedRange {
			if i < len(lm.resRangeIsMax) && lm.resRangeIsMax[i] {
				rr.End = proto.Int32(maxMessageSetExclusive)
			}
		}
		for _, xr := range lm.extRanges {
			if xr.isMax {
				xr.proto.End = proto.Int32(maxMessageSetExclusive)
			}
		}
	}
}

func (cs *compilerState) detectMapConflicts(low *loweredFile, lm *loweredMessage) {
	seenTypes := make(map[string]*loweredMessage, len(lm.nestedMsgs))
	for _, nm := range lm.nestedMsgs {
		nmName := nm.proto.GetName()
		if nmName == "" {
			continue
		}
		if prev, dup := seenTypes[nmName]; dup {
			if prev.isSyntheticMap || nm.isSyntheticMap {
				cs.addError(
					low,
					lm.nameSpan,
					CodeMapEntryConflict,
					fmt.Sprintf("Expanded map entry type %s conflicts with an existing nested message type.", nmName),
				)
				break
			}
		} else {
			seenTypes[nmName] = nm
		}
		cs.detectMapConflicts(low, nm)
	}

	for _, fld := range lm.fields {
		if entry, ok := seenTypes[fld.proto.GetName()]; ok && entry.isSyntheticMap {
			cs.addError(
				low,
				fld.nameSpan,
				CodeMapEntryConflict,
				fmt.Sprintf("Expanded map entry type %s conflicts with an existing field.", entry.proto.GetName()),
			)
		}
	}
	for _, ne := range lm.nestedEnums {
		if entry, ok := seenTypes[ne.proto.GetName()]; ok && entry.isSyntheticMap {
			cs.addError(
				low,
				ne.nameSpan,
				CodeMapEntryConflict,
				fmt.Sprintf("Expanded map entry type %s conflicts with an existing enum type.", entry.proto.GetName()),
			)
		}
	}
	for _, od := range lm.proto.GetOneofDecl() {
		if entry, ok := seenTypes[od.GetName()]; ok && entry.isSyntheticMap {
			cs.addError(
				low,
				lm.nameSpan,
				CodeMapEntryConflict,
				fmt.Sprintf("Expanded map entry type %s conflicts with an existing oneof type.", entry.proto.GetName()),
			)
		}
	}
}

func (cs *compilerState) lowerOneof(
	low *loweredFile,
	lm *loweredMessage,
	odView syntax.OneofDecl,
	msgSrcPath []int32,
	depth int,
) {
	mdp := lm.proto
	oIdx := int32(len(mdp.OneofDecl))
	oPath := append(slices.Clone(msgSrcPath), descriptor.PathMessageOneofDecl, oIdx)

	oName := ""
	oNameSpan := odView.Node().Span()
	if nm, ok := odView.NameToken(); ok {
		oName = nm.Text()
		oNameSpan = nm.Span()
	}
	oFull := joinFullName(lm.fullName, oName)
	oAnchor := scopeAnchor(lm.fullName, oName)
	odp := &descriptorpb.OneofDescriptorProto{
		Name: proto.String(oName),
	}
	mdp.OneofDecl = append(mdp.OneofDecl, odp)
	lm.oneofNameSpans = append(lm.oneofNameSpans, oNameSpan)
	low.ann.RecordMeta(oPath, descriptor.SourceMeta{
		Span:     odView.Node().Span(),
		NameSpan: oNameSpan,
		Node:     odView.Node(),
	})

	if oName != "" {
		if !cs.syms.register(&Symbol{
			FullName: oFull,
			Name:     oName,
			Parent:   lm.fullName,
			Kind:     SymbolOneof,
			File:     low.lf.Path,
			Span:     odView.Node().Span(),
			NameSpan: oNameSpan,
		}, cs.bag) {
			low.hadError = true
		}
	}

	var oneofOptSite *optionSite
	memberCount := 0
	for och := range odView.Node().ChildNodes() {
		switch och.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(och)
			if odp.Options == nil {
				odp.Options = &descriptorpb.OneofOptions{}
				oneofOptSite = &optionSite{
					optionsMsg:  odp.Options,
					optionsPath: append(slices.Clone(oPath), descriptor.PathOneofOptions),
					relativeTo:  oAnchor,
					targetType:  descriptorpb.FieldOptions_TARGET_TYPE_ONEOF,
				}
				low.optionSites = append(low.optionSites, oneofOptSite)
			}
			cs.appendOptionDecl(low, oneofOptSite, &odp.Options.UninterpretedOption, od)

		case cst.KindFieldDecl:
			fdView, _ := syntax.CastFieldDecl(och)
			fIdx := int32(len(mdp.Field))
			fPath := append(slices.Clone(msgSrcPath), descriptor.PathMessageField, fIdx)
			lf := cs.lowerRegularOrMapField(low, lm, fdView, &oIdx, fPath, msgSrcPath, depth)
			mdp.Field = append(mdp.Field, lf.proto)
			lm.fields = append(lm.fields, lf)
			low.allFields = append(low.allFields, lf)
			memberCount++

		case cst.KindGroupDecl:
			gdView, _ := syntax.CastGroupDecl(och)
			fIdx := int32(len(mdp.Field))
			mIdx := int32(len(mdp.NestedType))
			fPath := append(slices.Clone(msgSrcPath), descriptor.PathMessageField, fIdx)
			mPath := append(slices.Clone(msgSrcPath), descriptor.PathMessageNestedType, mIdx)
			gf, gm := cs.lowerGroup(low, gdView, lm, lm.fullName, &oIdx, false, fPath, mPath, depth+1)
			mdp.Field = append(mdp.Field, gf.proto)
			mdp.NestedType = append(mdp.NestedType, gm.proto)
			lm.fields = append(lm.fields, gf)
			lm.nestedMsgs = append(lm.nestedMsgs, gm)
			low.allFields = append(low.allFields, gf)
			memberCount++
		}
	}
	if memberCount == 0 && !low.lf.Tree.HasProtoErrors() {
		cs.addError(low, oNameSpan, CodeOneofInvalid, "oneof must have at least one field.")
	}
}

func (cs *compilerState) lowerRegularOrMapField(
	low *loweredFile,
	lm *loweredMessage,
	fdView syntax.FieldDecl,
	oneofIdx *int32,
	srcPath []int32,
	msgSrcPath []int32,
	parentDepth int,
) *loweredField {
	fName := ""
	fNameSpan := fdView.Node().Span()
	if nm, ok := fdView.NameToken(); ok {
		fName = nm.Text()
		fNameSpan = nm.Span()
	}
	var fNum int32
	hasValidTag := false
	tagSpan := fNameSpan
	if tagTok, ok := fdView.TagToken(); ok {
		tagSpan = tagTok.Span()
		if parsed, pOK := parsePositiveInt32Token(tagTok); pOK {
			fNum = parsed
			hasValidTag = true
		}
	}

	fullName := joinFullName(lm.fullName, fName)
	anchor := scopeAnchor(lm.fullName, fName)
	fdp := &descriptorpb.FieldDescriptorProto{
		Name:   proto.String(fName),
		Number: proto.Int32(fNum),
	}
	if oneofIdx != nil {
		fdp.OneofIndex = proto.Int32(*oneofIdx)
	}

	lf := &loweredField{
		proto:         fdp,
		fullName:      fullName,
		lookupAnchor:  anchor,
		containingMsg: lm,
		inRealOneof:   oneofIdx != nil,
		hasValidTag:   hasValidTag,
		tagSpan:       tagSpan,
		nameSpan:      fNameSpan,
	}
	low.ann.RecordMeta(srcPath, descriptor.SourceMeta{
		Span:     fdView.Node().Span(),
		NameSpan: fNameSpan,
		Node:     fdView.Node(),
	})

	if mt, isMap := fdView.MapType(); isMap {
		lf.isMap = true
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
		lf.typeRefSpan = mt.Node().Span()
		cs.populateMapEntry(low, lm, lf, mt, fdView, srcPath, msgSrcPath, parentDepth+1)
	} else {
		lbl := fdView.Label()
		switch lbl {
		case syntax.LabelOptional:
			lf.hasExplicitOpt = true
			fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
		case syntax.LabelRequired:
			fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_REQUIRED.Enum()
		case syntax.LabelRepeated:
			fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
		default:
			fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
		}
		if tr, ok := fdView.TypeRef(); ok {
			lf.typeRefSpan = tr.Node().Span()
			applyTypeRefToFieldProto(low.lf.Tree.Mode(), tr, fdp)
		}
		cs.applyFieldCompactOptions(low, lf, fdView, srcPath)
	}

	if fName != "" {
		if !cs.syms.register(&Symbol{
			FullName: fullName,
			Name:     fName,
			Parent:   lm.fullName,
			Kind:     SymbolField,
			File:     low.lf.Path,
			Span:     fdView.Node().Span(),
			NameSpan: fNameSpan,
		}, cs.bag) {
			low.hadError = true
		}
	}

	return lf
}

func (cs *compilerState) populateMapEntry(
	low *loweredFile,
	lm *loweredMessage,
	lf *loweredField,
	mt syntax.MapType,
	fdView syntax.FieldDecl,
	fieldSrcPath []int32,
	msgSrcPath []int32,
	entryDepth int,
) {
	cs.checkMessageDepth(low, lf.nameSpan, entryDepth)
	cs.applyFieldCompactOptions(low, lf, fdView, fieldSrcPath)

	entryName := mapEntryName(lf.proto.GetName())
	entryFullName := joinFullName(lm.fullName, entryName)
	lf.proto.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
	lf.proto.TypeName = proto.String("." + string(entryFullName))

	keyFDP := &descriptorpb.FieldDescriptorProto{
		Name:     proto.String("key"),
		Number:   proto.Int32(1),
		Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
		JsonName: proto.String("key"),
	}
	keySpan := mt.Node().Span()
	if kt, ok := mt.KeyType(); ok {
		keySpan = kt.Node().Span()
		if sc, scOK := kt.Scalar(low.lf.Tree.Mode()); scOK {
			if !isAllowedMapKeyScalar(sc) {
				cs.addError(low, keySpan, CodeMapKeyInvalid, "Key in map fields cannot be float/double, bytes or message types.")
			}
			keyFDP.Type = descriptorpb.FieldDescriptorProto_Type(sc).Enum()
		} else {
			keyFDP.TypeName = proto.String(kt.Text())
		}
	}

	valFDP := &descriptorpb.FieldDescriptorProto{
		Name:     proto.String("value"),
		Number:   proto.Int32(2),
		Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
		JsonName: proto.String("value"),
	}
	valSpan := mt.Node().Span()
	if vt, ok := mt.ValueType(); ok {
		valSpan = vt.Node().Span()
		applyTypeRefToFieldProto(low.lf.Tree.Mode(), vt, valFDP)
	}

	entryIdx := int32(len(lm.proto.NestedType))
	entryPath := append(slices.Clone(msgSrcPath), descriptor.PathMessageNestedType, entryIdx)

	entryMDP := &descriptorpb.DescriptorProto{
		Name:    proto.String(entryName),
		Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
		Field:   []*descriptorpb.FieldDescriptorProto{keyFDP, valFDP},
	}
	entryLM := &loweredMessage{
		file:           low,
		proto:          entryMDP,
		fullName:       entryFullName,
		parentMsg:      lm,
		isSyntheticMap: true,
		span:           fdView.Node().Span(),
		nameSpan:       lf.nameSpan,
	}

	keyFullName := joinFullName(entryFullName, "key")
	valFullName := joinFullName(entryFullName, "value")
	keyLF := &loweredField{
		proto:          keyFDP,
		fullName:       keyFullName,
		lookupAnchor:   scopeAnchor(entryFullName, "key"),
		containingMsg:  entryLM,
		isMapEntryPart: true,
		hasValidTag:    true,
		typeRefSpan:    keySpan,
		tagSpan:        keySpan,
		nameSpan:       keySpan,
	}
	valLF := &loweredField{
		proto:          valFDP,
		fullName:       valFullName,
		lookupAnchor:   scopeAnchor(entryFullName, "value"),
		containingMsg:  entryLM,
		isMapEntryPart: true,
		hasValidTag:    true,
		typeRefSpan:    valSpan,
		tagSpan:        valSpan,
		nameSpan:       valSpan,
	}
	entryLM.fields = []*loweredField{keyLF, valLF}

	if lf.proto.Options != nil {
		var featEntries []rawOptionEntry
		var mapSite *optionSite
		if len(low.optionSites) > 0 {
			last := low.optionSites[len(low.optionSites)-1]
			if slices.Equal(last.optionsPath, append(slices.Clone(fieldSrcPath), descriptor.PathFieldOptions)) {
				mapSite = last
			}
		}
		if mapSite != nil {
			for _, e := range mapSite.entries {
				parts := e.proto.GetName()
				if len(parts) > 0 && !parts[0].GetIsExtension() && parts[0].GetNamePart() == "features" {
					featEntries = append(featEntries, e)
				}
			}
		}
		if len(featEntries) > 0 {
			keyFDP.Options = &descriptorpb.FieldOptions{}
			valFDP.Options = &descriptorpb.FieldOptions{}
			keySite := &optionSite{
				optionsMsg:  keyFDP.Options,
				optionsPath: append(slices.Clone(entryPath), descriptor.PathMessageField, 0, descriptor.PathFieldOptions),
				relativeTo:  keyLF.lookupAnchor,
				targetType:  descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
				isMapEntry:  true,
			}
			valSite := &optionSite{
				optionsMsg:  valFDP.Options,
				optionsPath: append(slices.Clone(entryPath), descriptor.PathMessageField, 1, descriptor.PathFieldOptions),
				relativeTo:  valLF.lookupAnchor,
				targetType:  descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
				isMapEntry:  true,
			}
			for i, fe := range featEntries {
				kClone := proto.Clone(fe.proto).(*descriptorpb.UninterpretedOption)
				vClone := proto.Clone(fe.proto).(*descriptorpb.UninterpretedOption)
				keyFDP.Options.UninterpretedOption = append(keyFDP.Options.UninterpretedOption, kClone)
				valFDP.Options.UninterpretedOption = append(valFDP.Options.UninterpretedOption, vClone)
				ke := fe
				ke.proto = kClone
				ke.uninterpIndex = i
				ve := fe
				ve.proto = vClone
				ve.uninterpIndex = i
				keySite.entries = append(keySite.entries, ke)
				valSite.entries = append(valSite.entries, ve)
			}
			low.optionSites = append(low.optionSites, keySite, valSite)
		}
	}

	lm.proto.NestedType = append(lm.proto.NestedType, entryMDP)
	lm.nestedMsgs = append(lm.nestedMsgs, entryLM)
	low.allMessages = append(low.allMessages, entryLM)
	low.allFields = append(low.allFields, keyLF, valLF)

	if !cs.syms.register(&Symbol{
		FullName:   entryFullName,
		Name:       entryName,
		Parent:     lm.fullName,
		Kind:       SymbolMessage,
		File:       low.lf.Path,
		Span:       entryLM.span,
		NameSpan:   entryLM.nameSpan,
		IsMapEntry: true,
	}, cs.bag) {
		low.hadError = true
	} else {
		cs.msgsByFull[entryFullName] = entryLM
		cs.syms.register(&Symbol{
			FullName: keyLF.fullName,
			Name:     "key",
			Parent:   entryFullName,
			Kind:     SymbolField,
			File:     low.lf.Path,
			Span:     keySpan,
			NameSpan: keySpan,
		}, cs.bag)
		cs.syms.register(&Symbol{
			FullName: valLF.fullName,
			Name:     "value",
			Parent:   entryFullName,
			Kind:     SymbolField,
			File:     low.lf.Path,
			Span:     valSpan,
			NameSpan: valSpan,
		}, cs.bag)
	}
}

func (cs *compilerState) lowerGroup(
	low *loweredFile,
	gdView syntax.GroupDecl,
	containingMsg *loweredMessage,
	lexicalScope protoreflect.FullName,
	oneofIdx *int32,
	isExtension bool,
	fieldSrcPath []int32,
	msgSrcPath []int32,
	depth int,
) (*loweredField, *loweredMessage) {
	groupName := ""
	groupNameSpan := gdView.Node().Span()
	if nm, ok := gdView.NameToken(); ok {
		groupName = nm.Text()
		groupNameSpan = nm.Span()
	}
	fieldName := asciiLower(groupName)

	var fNum int32
	hasValidTag := false
	tagSpan := groupNameSpan
	if tagTok, ok := gdView.TagToken(); ok {
		tagSpan = tagTok.Span()
		if parsed, pOK := parsePositiveInt32Token(tagTok); pOK {
			fNum = parsed
			hasValidTag = true
		}
	}

	msgFullName := joinFullName(lexicalScope, groupName)
	fldFullName := joinFullName(lexicalScope, fieldName)
	fldAnchor := scopeAnchor(lexicalScope, fieldName)

	fdp := &descriptorpb.FieldDescriptorProto{
		Name:     proto.String(fieldName),
		Number:   proto.Int32(fNum),
		Type:     descriptorpb.FieldDescriptorProto_TYPE_GROUP.Enum(),
		TypeName: proto.String(groupName),
	}
	switch gdView.Label() {
	case syntax.LabelRequired:
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_REQUIRED.Enum()
	case syntax.LabelRepeated:
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
	default:
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
	}
	if oneofIdx != nil {
		fdp.OneofIndex = proto.Int32(*oneofIdx)
	}

	if low.ed == edition.Proto3 {
		cs.addError(low, groupNameSpan, CodeProto3Restriction, "Groups are not supported in proto3 syntax.")
	}

	lf := &loweredField{
		proto:         fdp,
		fullName:      fldFullName,
		lookupAnchor:  fldAnchor,
		containingMsg: containingMsg,
		isExtension:   isExtension,
		isGroup:       true,
		inRealOneof:   oneofIdx != nil,
		hasValidTag:   hasValidTag,
		typeRefSpan:   groupNameSpan,
		tagSpan:       tagSpan,
		nameSpan:      groupNameSpan,
	}
	low.ann.RecordMeta(fieldSrcPath, descriptor.SourceMeta{
		Span:     gdView.Node().Span(),
		NameSpan: groupNameSpan,
		Node:     gdView.Node(),
	})

	if copts, ok := gdView.Options(); ok {
		cs.applyCompactOptionsNode(low, lf, copts, fieldSrcPath)
	}

	mdp := &descriptorpb.DescriptorProto{
		Name: proto.String(groupName),
	}
	gm := &loweredMessage{
		file:      low,
		proto:     mdp,
		fullName:  msgFullName,
		parentMsg: containingMsg,
		isGroup:   true,
		span:      gdView.Node().Span(),
		nameSpan:  groupNameSpan,
	}
	low.allMessages = append(low.allMessages, gm)
	low.ann.RecordMeta(msgSrcPath, descriptor.SourceMeta{
		Span:     gm.span,
		NameSpan: groupNameSpan,
		Node:     gdView.Node(),
	})

	withinDepth := cs.checkMessageDepth(low, groupNameSpan, depth)

	if groupName != "" {
		if !cs.syms.register(&Symbol{
			FullName: msgFullName,
			Name:     groupName,
			Parent:   lexicalScope,
			Kind:     SymbolMessage,
			File:     low.lf.Path,
			Span:     gm.span,
			NameSpan: groupNameSpan,
		}, cs.bag) {
			low.hadError = true
		} else {
			cs.msgsByFull[msgFullName] = gm
		}
	}
	if fieldName != "" {
		symKind := SymbolField
		if isExtension {
			symKind = SymbolExtension
		}
		if !cs.syms.register(&Symbol{
			FullName: fldFullName,
			Name:     fieldName,
			Parent:   lexicalScope,
			Kind:     symKind,
			File:     low.lf.Path,
			Span:     gdView.Node().Span(),
			NameSpan: groupNameSpan,
		}, cs.bag) {
			low.hadError = true
		}
	}

	if withinDepth {
		cs.lowerMessageBody(low, gm, gdView.Node(), msgSrcPath, depth, scopeAnchor(lexicalScope, groupName))
	}
	return lf, gm
}

func (cs *compilerState) lowerExtendBlock(
	low *loweredFile,
	xdView syntax.ExtendDecl,
	lexicalParentMsg *loweredMessage,
	lexicalScope protoreflect.FullName,
	dstExts *[]*descriptorpb.FieldDescriptorProto,
	dstGroupMsgs *[]*descriptorpb.DescriptorProto,
	extBasePath []int32,
	groupMsgBasePath []int32,
	enclosingDepth int,
) {
	extendeeName := ""
	extendeeSpan := xdView.Node().Span()
	if tr, ok := xdView.Extendee(); ok {
		extendeeName = tr.Text()
		extendeeSpan = tr.Node().Span()
	}

	for ch := range xdView.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindFieldDecl:
			fdView, _ := syntax.CastFieldDecl(ch)
			eIdx := int32(len(*dstExts))
			ePath := append(slices.Clone(extBasePath), eIdx)
			lf := cs.lowerExtensionField(low, fdView, lexicalParentMsg, lexicalScope, extendeeName, extendeeSpan, ePath)
			*dstExts = append(*dstExts, lf.proto)
			low.extensions = append(low.extensions, lf)
			low.allFields = append(low.allFields, lf)

		case cst.KindGroupDecl:
			gdView, _ := syntax.CastGroupDecl(ch)
			eIdx := int32(len(*dstExts))
			mIdx := int32(len(*dstGroupMsgs))
			ePath := append(slices.Clone(extBasePath), eIdx)
			mPath := append(slices.Clone(groupMsgBasePath), mIdx)
			gf, gm := cs.lowerGroup(low, gdView, lexicalParentMsg, lexicalScope, nil, true, ePath, mPath, enclosingDepth+1)
			gf.proto.Extendee = proto.String(extendeeName)
			gf.extendeeSpan = extendeeSpan
			*dstExts = append(*dstExts, gf.proto)
			*dstGroupMsgs = append(*dstGroupMsgs, gm.proto)
			if lexicalParentMsg != nil {
				lexicalParentMsg.nestedMsgs = append(lexicalParentMsg.nestedMsgs, gm)
			} else {
				low.messages = append(low.messages, gm)
			}
			low.extensions = append(low.extensions, gf)
			low.allFields = append(low.allFields, gf)
		}
	}
}

func (cs *compilerState) lowerExtensionField(
	low *loweredFile,
	fdView syntax.FieldDecl,
	lexicalParentMsg *loweredMessage,
	lexicalScope protoreflect.FullName,
	extendeeName string,
	extendeeSpan span.Span,
	srcPath []int32,
) *loweredField {
	fName := ""
	fNameSpan := fdView.Node().Span()
	if nm, ok := fdView.NameToken(); ok {
		fName = nm.Text()
		fNameSpan = nm.Span()
	}
	var fNum int32
	hasValidTag := false
	tagSpan := fNameSpan
	if tagTok, ok := fdView.TagToken(); ok {
		tagSpan = tagTok.Span()
		if parsed, pOK := parsePositiveInt32Token(tagTok); pOK {
			fNum = parsed
			hasValidTag = true
		}
	}
	fullName := joinFullName(lexicalScope, fName)
	anchor := scopeAnchor(lexicalScope, fName)
	fdp := &descriptorpb.FieldDescriptorProto{
		Name:     proto.String(fName),
		Number:   proto.Int32(fNum),
		Extendee: proto.String(extendeeName),
	}
	switch fdView.Label() {
	case syntax.LabelRequired:
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_REQUIRED.Enum()
	case syntax.LabelRepeated:
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
	case syntax.LabelOptional:
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
		if low.ed == edition.Proto3 {
			fdp.Proto3Optional = proto.Bool(true)
		}
	default:
		fdp.Label = descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
	}

	lf := &loweredField{
		proto:         fdp,
		fullName:      fullName,
		lookupAnchor:  anchor,
		containingMsg: lexicalParentMsg,
		isExtension:   true,
		hasValidTag:   hasValidTag,
		extendeeSpan:  extendeeSpan,
		tagSpan:       tagSpan,
		nameSpan:      fNameSpan,
	}
	if tr, ok := fdView.TypeRef(); ok {
		lf.typeRefSpan = tr.Node().Span()
		applyTypeRefToFieldProto(low.lf.Tree.Mode(), tr, fdp)
	}
	low.ann.RecordMeta(srcPath, descriptor.SourceMeta{
		Span:     fdView.Node().Span(),
		NameSpan: fNameSpan,
		Node:     fdView.Node(),
	})
	cs.applyFieldCompactOptions(low, lf, fdView, srcPath)

	if fName != "" {
		if !cs.syms.register(&Symbol{
			FullName: fullName,
			Name:     fName,
			Parent:   lexicalScope,
			Kind:     SymbolExtension,
			File:     low.lf.Path,
			Span:     fdView.Node().Span(),
			NameSpan: fNameSpan,
		}, cs.bag) {
			low.hadError = true
		}
	}
	return lf
}

func (cs *compilerState) lowerExtensionsDecl(
	low *loweredFile,
	lm *loweredMessage,
	xdView syntax.ExtensionsDecl,
	msgSrcPath []int32,
	msgAnchor protoreflect.FullName,
) {
	if low.ed == edition.Proto3 {
		cs.addError(low, xdView.Node().Span(), CodeProto3Restriction, "Extension ranges are not allowed in proto3.")
	}
	maxExcl := maxNormalRangeExclusive
	if lm.isMessageSetHint {
		maxExcl = maxMessageSetExclusive
	}
	copts, hasOpts := xdView.Options()

	for rng := range xdView.Ranges() {
		rIdx := int32(len(lm.proto.ExtensionRange))
		var startNum int32
		validSyntax := false
		if st, ok := rng.StartToken(); ok {
			if n, nOK := parsePositiveInt32Token(st); nOK && n < math.MaxInt32 {
				startNum = n
				validSyntax = true
			}
		}
		endExcl := startNum
		if validSyntax {
			endExcl = startNum + 1
		}
		isMax := rng.IsMax()
		if isMax {
			endExcl = maxExcl
		} else if endTok, ok := rng.EndToken(); ok {
			if n, nOK := parsePositiveInt32Token(endTok); nOK && n < math.MaxInt32 {
				endExcl = n + 1
			} else {
				validSyntax = false
			}
		}

		xrProto := &descriptorpb.DescriptorProto_ExtensionRange{
			Start: proto.Int32(startNum),
			End:   proto.Int32(endExcl),
		}
		lxr := &loweredExtRange{
			proto:       xrProto,
			span:        rng.Node().Span(),
			isMax:       isMax,
			validSyntax: validSyntax,
		}
		rPath := append(slices.Clone(msgSrcPath), descriptor.PathMessageExtensionRange, rIdx)
		low.ann.RecordMeta(rPath, descriptor.SourceMeta{
			Span:     rng.Node().Span(),
			NameSpan: rng.Node().Span(),
			Node:     rng.Node(),
		})

		if hasOpts {
			xrProto.Options = &descriptorpb.ExtensionRangeOptions{}
			site := &optionSite{
				optionsMsg:  xrProto.Options,
				optionsPath: append(slices.Clone(rPath), descriptor.PathExtensionRangeOptions),
				relativeTo:  msgAnchor,
				targetType:  descriptorpb.FieldOptions_TARGET_TYPE_EXTENSION_RANGE,
			}
			cs.appendCompactOptions(low, site, &xrProto.Options.UninterpretedOption, copts, nil, nil)
			if len(xrProto.Options.UninterpretedOption) > 0 {
				low.optionSites = append(low.optionSites, site)
			} else {
				xrProto.Options = nil
			}
		}
		lm.proto.ExtensionRange = append(lm.proto.ExtensionRange, xrProto)
		lm.extRanges = append(lm.extRanges, lxr)
	}
}

func (cs *compilerState) lowerMessageReserved(
	low *loweredFile,
	lm *loweredMessage,
	rdView syntax.ReservedDecl,
) {
	maxExcl := maxNormalRangeExclusive
	if lm.isMessageSetHint {
		maxExcl = maxMessageSetExclusive
	}
	for rng := range rdView.Ranges() {
		var startNum int32
		validSyntax := false
		if startEl, ok := rng.StartElement(); ok {
			if n, nOK := parseSignedInt32Element(startEl); nOK && n < math.MaxInt32 {
				startNum = n
				validSyntax = true
			}
		}
		endExcl := startNum
		if validSyntax {
			endExcl = startNum + 1
		}
		isMax := rng.IsMax()
		if isMax {
			endExcl = maxExcl
		} else if endEl, ok := rng.EndElement(); ok {
			if n, nOK := parseSignedInt32Element(endEl); nOK && n < math.MaxInt32 {
				endExcl = n + 1
			} else {
				validSyntax = false
			}
		}
		lm.proto.ReservedRange = append(lm.proto.ReservedRange, &descriptorpb.DescriptorProto_ReservedRange{
			Start: proto.Int32(startNum),
			End:   proto.Int32(endExcl),
		})
		lm.resRangeSpans = append(lm.resRangeSpans, rng.Node().Span())
		lm.resRangeIsMax = append(lm.resRangeIsMax, isMax)
		lm.resRangeValid = append(lm.resRangeValid, validSyntax)
	}
	for sl := range rdView.StringNames() {
		if unq, ok := sl.Unescaped(); ok {
			lm.proto.ReservedName = append(lm.proto.ReservedName, unq)
			lm.resNameSpans = append(lm.resNameSpans, sl.Node().Span())
		}
	}
	for id := range rdView.IdentNames() {
		lm.proto.ReservedName = append(lm.proto.ReservedName, id.Text())
		lm.resNameSpans = append(lm.resNameSpans, id.Span())
	}
}

func (cs *compilerState) lowerEnumReserved(
	low *loweredFile,
	le *loweredEnum,
	rdView syntax.ReservedDecl,
) {
	for rng := range rdView.Ranges() {
		var startNum int32
		validSyntax := false
		if startEl, ok := rng.StartElement(); ok {
			if n, nOK := parseSignedInt32Element(startEl); nOK {
				startNum = n
				validSyntax = true
			}
		}
		endIncl := startNum
		if rng.IsMax() {
			endIncl = math.MaxInt32
		} else if endEl, ok := rng.EndElement(); ok {
			if n, nOK := parseSignedInt32Element(endEl); nOK {
				endIncl = n
			} else {
				validSyntax = false
			}
		}
		le.proto.ReservedRange = append(le.proto.ReservedRange, &descriptorpb.EnumDescriptorProto_EnumReservedRange{
			Start: proto.Int32(startNum),
			End:   proto.Int32(endIncl),
		})
		le.resRangeSpans = append(le.resRangeSpans, rng.Node().Span())
		le.resRangeValid = append(le.resRangeValid, validSyntax)
	}
	for sl := range rdView.StringNames() {
		if unq, ok := sl.Unescaped(); ok {
			le.proto.ReservedName = append(le.proto.ReservedName, unq)
			le.resNameSpans = append(le.resNameSpans, sl.Node().Span())
		}
	}
	for id := range rdView.IdentNames() {
		le.proto.ReservedName = append(le.proto.ReservedName, id.Text())
		le.resNameSpans = append(le.resNameSpans, id.Span())
	}
}

func (cs *compilerState) lowerService(
	low *loweredFile,
	sdView syntax.ServiceDecl,
	srcPath []int32,
) *loweredService {
	sName := ""
	sNameSpan := sdView.Node().Span()
	if nm, ok := sdView.NameToken(); ok {
		sName = nm.Text()
		sNameSpan = nm.Span()
	}
	sFull := joinFullName(low.pkg, sName)
	sAnchor := scopeAnchor(low.pkg, sName)
	sdp := &descriptorpb.ServiceDescriptorProto{
		Name: proto.String(sName),
	}
	ls := &loweredService{
		file:     low,
		proto:    sdp,
		fullName: sFull,
		span:     sdView.Node().Span(),
		nameSpan: sNameSpan,
	}
	low.ann.RecordMeta(srcPath, descriptor.SourceMeta{
		Span:     ls.span,
		NameSpan: sNameSpan,
		Node:     sdView.Node(),
	})

	if sName != "" {
		if !cs.syms.register(&Symbol{
			FullName: sFull,
			Name:     sName,
			Parent:   low.pkg,
			Kind:     SymbolService,
			File:     low.lf.Path,
			Span:     ls.span,
			NameSpan: sNameSpan,
		}, cs.bag) {
			low.hadError = true
		}
	}

	var svcOptSite *optionSite
	for ch := range sdView.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			if sdp.Options == nil {
				sdp.Options = &descriptorpb.ServiceOptions{}
				svcOptSite = &optionSite{
					optionsMsg:  sdp.Options,
					optionsPath: append(slices.Clone(srcPath), descriptor.PathServiceOptions),
					relativeTo:  sAnchor,
					targetType:  descriptorpb.FieldOptions_TARGET_TYPE_SERVICE,
				}
				low.optionSites = append(low.optionSites, svcOptSite)
			}
			cs.appendOptionDecl(low, svcOptSite, &sdp.Options.UninterpretedOption, od)

		case cst.KindMethodDecl:
			mdView, _ := syntax.CastMethodDecl(ch)
			mIdx := int32(len(sdp.Method))
			mPath := append(slices.Clone(srcPath), descriptor.PathServiceMethod, mIdx)
			lm := cs.lowerMethod(low, ls, mdView, mPath)
			sdp.Method = append(sdp.Method, lm.proto)
			ls.methods = append(ls.methods, lm)
		}
	}
	return ls
}

func (cs *compilerState) lowerMethod(
	low *loweredFile,
	ls *loweredService,
	mdView syntax.MethodDecl,
	srcPath []int32,
) *loweredMethod {
	mName := ""
	mNameSpan := mdView.Node().Span()
	if nm, ok := mdView.NameToken(); ok {
		mName = nm.Text()
		mNameSpan = nm.Span()
	}
	mFull := joinFullName(ls.fullName, mName)
	mAnchor := scopeAnchor(ls.fullName, mName)
	mdp := &descriptorpb.MethodDescriptorProto{
		Name: proto.String(mName),
	}
	lm := &loweredMethod{
		proto:        mdp,
		fullName:     mFull,
		lookupAnchor: mAnchor,
		span:         mdView.Node().Span(),
		nameSpan:     mNameSpan,
	}
	if inType, ok := mdView.Input(); ok {
		if inType.IsStreaming() {
			mdp.ClientStreaming = proto.Bool(true)
		}
		if tr, tOK := inType.TypeRef(); tOK {
			mdp.InputType = proto.String(tr.Text())
			lm.inSpan = tr.Node().Span()
		}
	}
	if outType, ok := mdView.Output(); ok {
		if outType.IsStreaming() {
			mdp.ServerStreaming = proto.Bool(true)
		}
		if tr, tOK := outType.TypeRef(); tOK {
			mdp.OutputType = proto.String(tr.Text())
			lm.outSpan = tr.Node().Span()
		}
	}
	low.ann.RecordMeta(srcPath, descriptor.SourceMeta{
		Span:     lm.span,
		NameSpan: mNameSpan,
		Node:     mdView.Node(),
	})

	if mName != "" {
		if !cs.syms.register(&Symbol{
			FullName: mFull,
			Name:     mName,
			Parent:   ls.fullName,
			Kind:     SymbolMethod,
			File:     low.lf.Path,
			Span:     lm.span,
			NameSpan: mNameSpan,
		}, cs.bag) {
			low.hadError = true
		}
	}

	if _, hasBrace := mdView.LBrace(); hasBrace {
		// Braced RPC declarations (`rpc Foo(In) returns (Out) {}`) always
		// materialize an explicit MethodOptions message even when empty.
		mdp.Options = &descriptorpb.MethodOptions{}
	}
	var methOptSite *optionSite
	for od := range mdView.Options() {
		if methOptSite == nil {
			if mdp.Options == nil {
				mdp.Options = &descriptorpb.MethodOptions{}
			}
			methOptSite = &optionSite{
				optionsMsg:  mdp.Options,
				optionsPath: append(slices.Clone(srcPath), descriptor.PathMethodOptions),
				relativeTo:  mAnchor,
				targetType:  descriptorpb.FieldOptions_TARGET_TYPE_METHOD,
			}
			low.optionSites = append(low.optionSites, methOptSite)
		}
		cs.appendOptionDecl(low, methOptSite, &mdp.Options.UninterpretedOption, od)
	}
	return lm
}

func (cs *compilerState) applyFieldCompactOptions(
	low *loweredFile,
	lf *loweredField,
	fdView syntax.FieldDecl,
	srcPath []int32,
) {
	copts, ok := fdView.Options()
	if !ok {
		return
	}
	cs.applyCompactOptionsNode(low, lf, copts, srcPath)
}

func (cs *compilerState) applyCompactOptionsNode(
	low *loweredFile,
	lf *loweredField,
	copts syntax.CompactOptions,
	srcPath []int32,
) {
	fopts := &descriptorpb.FieldOptions{}
	site := &optionSite{
		optionsMsg:  fopts,
		optionsPath: append(slices.Clone(srcPath), descriptor.PathFieldOptions),
		relativeTo:  lf.lookupAnchor,
		targetType:  descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
	}
	cs.appendCompactOptions(
		low,
		site,
		&fopts.UninterpretedOption,
		copts,
		func(_ syntax.OptionAssign, val cst.Element) {
			lf.hasDefaultElem = true
			lf.defaultElem = val
			lf.defaultSpan = val.Span()
		},
		func(_ syntax.OptionAssign, val cst.Element) {
			if nd, ok := val.AsNode(); ok {
				if sl, sOK := syntax.CastStringLiteral(nd); sOK {
					if unq, uOK := sl.Unescaped(); uOK {
						lf.proto.JsonName = proto.String(unq)
						lf.hasCustomJSON = true
						lf.jsonSpan = val.Span()
					}
				}
			}
		},
	)
	if len(fopts.UninterpretedOption) > 0 {
		lf.proto.Options = fopts
		low.optionSites = append(low.optionSites, site)
	}
}

func (cs *compilerState) appendOptionDecl(
	low *loweredFile,
	site *optionSite,
	dst *[]*descriptorpb.UninterpretedOption,
	od syntax.OptionDecl,
) {
	oname, ok := od.Name()
	if !ok {
		return
	}
	val, vOK := od.ValueElement()
	if !vOK {
		return
	}
	entry, eOK := buildUninterpretedOption(oname, val)
	if !eOK {
		return
	}
	entry.uninterpIndex = len(*dst)
	*dst = append(*dst, entry.proto)
	site.entries = append(site.entries, entry)
}

func (cs *compilerState) appendCompactOptions(
	_ *loweredFile,
	site *optionSite,
	dst *[]*descriptorpb.UninterpretedOption,
	copts syntax.CompactOptions,
	onDefault func(syntax.OptionAssign, cst.Element),
	onJSONName func(syntax.OptionAssign, cst.Element),
) {
	for assign := range copts.Entries() {
		oname, ok := assign.Name()
		if !ok {
			continue
		}
		val, vOK := assign.ValueElement()
		if !vOK {
			continue
		}
		canon := oname.Canonical()
		if onDefault != nil && canon == "default" {
			onDefault(assign, val)
			continue
		}
		if onJSONName != nil && canon == "json_name" {
			onJSONName(assign, val)
			continue
		}
		entry, eOK := buildUninterpretedOption(oname, val)
		if !eOK {
			continue
		}
		entry.uninterpIndex = len(*dst)
		*dst = append(*dst, entry.proto)
		site.entries = append(site.entries, entry)
	}
}

func hasNonEmptyOptionNameParts(oname syntax.OptionName) bool {
	for part := range oname.Parts() {
		if part.Text() != "" {
			return true
		}
	}
	return false
}

func buildUninterpretedOption(
	oname syntax.OptionName,
	val cst.Element,
) (rawOptionEntry, bool) {
	var parts []*descriptorpb.UninterpretedOption_NamePart
	for part := range oname.Parts() {
		txt := part.Text()
		if txt == "" {
			continue
		}
		parts = append(parts, &descriptorpb.UninterpretedOption_NamePart{
			NamePart:    proto.String(txt),
			IsExtension: proto.Bool(part.IsExtension()),
		})
	}
	if len(parts) == 0 {
		return rawOptionEntry{}, false
	}

	uo, msgLit, hasMsgLit, _, ok := decodeStage1OptionValue(val, true)
	if !ok {
		return rawOptionEntry{}, false
	}
	uo.Name = parts
	return rawOptionEntry{
		proto:         uo,
		nameView:      oname,
		valueElem:     val,
		msgLiteral:    msgLit,
		hasMsgLiteral: hasMsgLit,
	}, true
}

// decodeStage1OptionValue classifies a CST option value element into its
// Stage-1 UninterpretedOption scalar/aggregate slot and corresponding
// SourceCodeInfo value field tag (3..8). Both lowering and SourceCodeInfo
// synthesis call this single helper so UninterpretedOption indices never drift.
func decodeStage1OptionValue(
	val cst.Element,
	populateProto bool,
) (uo *descriptorpb.UninterpretedOption, msgLit syntax.MessageLiteral, hasMsgLit bool, valTag int32, ok bool) {
	if populateProto {
		uo = &descriptorpb.UninterpretedOption{}
	}
	if tok, tOK := val.AsToken(); tOK {
		switch tok.Kind() {
		case token.KindIdent:
			if populateProto {
				uo.IdentifierValue = proto.String(tok.Text())
			}
			return uo, syntax.MessageLiteral{}, false, 3, true
		case token.KindInt:
			raw := tok.Text()
			if u, uOK := token.ParseUintLiteral(raw, math.MaxUint64); uOK && raw != "0x" && raw != "0X" {
				if populateProto {
					uo.PositiveIntValue = proto.Uint64(u)
				}
				return uo, syntax.MessageLiteral{}, false, 4, true
			}
			if token.IntBase(raw) == 10 {
				if f, fOK := token.ParseFloatLiteral(raw); fOK {
					if populateProto {
						uo.DoubleValue = proto.Float64(f)
					}
					return uo, syntax.MessageLiteral{}, false, 6, true
				}
			}
			return nil, syntax.MessageLiteral{}, false, 0, false
		case token.KindFloat:
			if f, fOK := token.ParseFloatLiteral(tok.Text()); fOK {
				if populateProto {
					uo.DoubleValue = proto.Float64(f)
				}
				return uo, syntax.MessageLiteral{}, false, 6, true
			}
			return nil, syntax.MessageLiteral{}, false, 0, false
		default:
			return nil, syntax.MessageLiteral{}, false, 0, false
		}
	}

	nd, nOK := val.AsNode()
	if !nOK {
		return nil, syntax.MessageLiteral{}, false, 0, false
	}
	switch nd.Kind() {
	case cst.KindStringLiteral:
		sl, _ := syntax.CastStringLiteral(nd)
		if unq, uOK := sl.Unescaped(); uOK {
			if populateProto {
				uo.StringValue = []byte(unq)
			}
			return uo, syntax.MessageLiteral{}, false, 7, true
		}
	case cst.KindMessageLiteral:
		ml, _ := syntax.CastMessageLiteral(nd)
		if populateProto {
			uo.AggregateValue = proto.String(formatAggregateBody(ml))
		}
		return uo, ml, true, 8, true
	case cst.KindSignedNumber:
		sn, _ := syntax.CastSignedNumber(nd)
		_, neg := sn.Minus()
		lit, lOK := sn.Literal()
		if !lOK {
			return nil, syntax.MessageLiteral{}, false, 0, false
		}
		switch lit.Kind() {
		case token.KindIdent:
			if neg {
				switch lit.Text() {
				case "inf":
					if populateProto {
						uo.DoubleValue = proto.Float64(math.Inf(-1))
					}
					return uo, syntax.MessageLiteral{}, false, 3, true
				case "nan":
					if populateProto {
						uo.DoubleValue = proto.Float64(math.NaN())
					}
					return uo, syntax.MessageLiteral{}, false, 3, true
				}
				return nil, syntax.MessageLiteral{}, false, 0, false
			}
			if populateProto {
				uo.IdentifierValue = proto.String(lit.Text())
			}
			return uo, syntax.MessageLiteral{}, false, 3, true
		case token.KindInt:
			raw := lit.Text()
			if raw == "0x" || raw == "0X" {
				return nil, syntax.MessageLiteral{}, false, 0, false
			}
			if neg {
				if u, uOK := token.ParseUintLiteral(raw, 1<<63); uOK {
					if populateProto {
						uo.NegativeIntValue = proto.Int64(-int64(u))
					}
					return uo, syntax.MessageLiteral{}, false, 5, true
				}
				if token.IntBase(raw) == 10 {
					if f, fOK := token.ParseFloatLiteral(raw); fOK {
						if populateProto {
							uo.DoubleValue = proto.Float64(-f)
						}
						return uo, syntax.MessageLiteral{}, false, 6, true
					}
				}
				return nil, syntax.MessageLiteral{}, false, 0, false
			}
			if u, uOK := token.ParseUintLiteral(raw, math.MaxUint64); uOK {
				if populateProto {
					uo.PositiveIntValue = proto.Uint64(u)
				}
				return uo, syntax.MessageLiteral{}, false, 4, true
			}
			if token.IntBase(raw) == 10 {
				if f, fOK := token.ParseFloatLiteral(raw); fOK {
					if populateProto {
						uo.DoubleValue = proto.Float64(f)
					}
					return uo, syntax.MessageLiteral{}, false, 6, true
				}
			}
		case token.KindFloat:
			if f, fOK := token.ParseFloatLiteral(lit.Text()); fOK {
				if neg {
					f = -f
				}
				if populateProto {
					uo.DoubleValue = proto.Float64(f)
				}
				return uo, syntax.MessageLiteral{}, false, 6, true
			}
		}
	}
	return nil, syntax.MessageLiteral{}, false, 0, false
}

// formatAggregateBody strips the outer `{` and `}` delimiters of ml and blanks
// .proto `//` and `/* ... */` comments into spaces/newlines while preserving
// inner whitespace and coordinates verbatim.
func formatAggregateBody(ml syntax.MessageLiteral) string {
	openTok, hasOpen := ml.OpenDelimiter()
	closeTok, hasClose := ml.CloseDelimiter()
	raw := ml.Node().Green().Bytes()
	start := 0
	end := len(raw)
	base := int(ml.Node().FullSpan().Start)
	if hasOpen {
		start = int(openTok.Span().End) - base
	}
	if hasClose {
		end = int(closeTok.Span().Start) - base
	}
	if start < 0 || end < start || end > len(raw) {
		return ""
	}
	return blankProtoComments(raw[start:end])
}

func blankProtoComments(src []byte) string {
	var out []byte
	for i := 0; i < len(src); {
		c := src[i]
		if c == '"' || c == '\'' {
			quote := c
			out = append(out, c)
			i++
			for i < len(src) {
				b := src[i]
				out = append(out, b)
				i++
				if b == '\\' && i < len(src) {
					out = append(out, src[i])
					i++
					continue
				}
				if b == quote || b == '\n' {
					break
				}
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			for i < len(src) && src[i] != '\n' {
				out = append(out, ' ')
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			out = append(out, ' ', ' ')
			i += 2
			for i < len(src) {
				if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
					out = append(out, ' ', ' ')
					i += 2
					break
				}
				if src[i] == '\n' {
					out = append(out, '\n')
				} else {
					out = append(out, ' ')
				}
				i++
			}
			continue
		}
		out = append(out, c)
		i++
	}
	return string(out)
}

func (cs *compilerState) crossLinkAndValidateStructure(low *loweredFile) {
	for _, le := range low.allEnums {
		cs.validateEnumStructure(low, le)
	}
	for _, lm := range low.allMessages {
		if !lm.isSyntheticMap {
			cs.validateMessageStructure(low, lm)
		}
	}
	for _, lf := range low.allFields {
		cs.crossLinkField(low, lf)
	}
	for _, ls := range low.services {
		for _, lm := range ls.methods {
			cs.crossLinkMethod(low, lm)
		}
	}
}

type indexedRange struct {
	lo      int32
	hi      int32
	origIdx int
}

type int32RangeIndex struct {
	items     []indexedRange
	treeMaxHi []int32
}

func buildInt32RangeIndex(items []indexedRange) int32RangeIndex {
	if len(items) == 0 {
		return int32RangeIndex{}
	}
	slices.SortFunc(items, func(a, b indexedRange) int {
		if c := cmp.Compare(a.lo, b.lo); c != 0 {
			return c
		}
		return cmp.Compare(a.origIdx, b.origIdx)
	})
	treeMaxHi := make([]int32, len(items))
	var fill func(l, r int) int32
	fill = func(l, r int) int32 {
		mid := l + (r-l)/2
		m := items[mid].hi
		if l < mid {
			if lm := fill(l, mid-1); lm > m {
				m = lm
			}
		}
		if mid < r {
			if rm := fill(mid+1, r); rm > m {
				m = rm
			}
		}
		treeMaxHi[mid] = m
		return m
	}
	fill(0, len(items)-1)
	return int32RangeIndex{items: items, treeMaxHi: treeMaxHi}
}

// overlaps returns all indexed ranges intersecting closed interval [lo, hi]
// (optionally restricted to origIdx < maxOrigIdx when maxOrigIdx >= 0) in
// ascending original declaration order.
func (idx int32RangeIndex) overlaps(lo, hi int32, maxOrigIdx int) []indexedRange {
	if len(idx.items) == 0 {
		return nil
	}
	var hits []indexedRange
	var search func(l, r int)
	search = func(l, r int) {
		if l > r {
			return
		}
		mid := l + (r-l)/2
		if idx.treeMaxHi[mid] < lo {
			return
		}
		if l < mid {
			search(l, mid-1)
		}
		item := idx.items[mid]
		if item.lo <= hi && item.hi >= lo && (maxOrigIdx < 0 || item.origIdx < maxOrigIdx) {
			hits = append(hits, item)
		}
		if mid < r && item.lo <= hi {
			search(mid+1, r)
		}
	}
	search(0, len(idx.items)-1)
	if len(hits) > 1 {
		slices.SortFunc(hits, func(a, b indexedRange) int {
			return cmp.Compare(a.origIdx, b.origIdx)
		})
	}
	return hits
}

func (cs *compilerState) validateEnumStructure(low *loweredFile, le *loweredEnum) {
	if len(le.values) == 0 {
		cs.addError(low, le.nameSpan, CodeEnumEmpty, "Enums must contain at least one value.")
	} else if low.ed == edition.Proto3 && le.values[0].proto.GetNumber() != 0 {
		cs.addError(low, le.values[0].numSpan, CodeEnumFirstZero, "The first enum value must be zero for open enums.")
	}

	// Validate reserved ranges `[start, end]` inclusive!
	rrs := le.proto.GetReservedRange()
	validEnumRanges := make([]indexedRange, 0, len(rrs))
	for i, r1 := range rrs {
		if i < len(le.resRangeValid) && !le.resRangeValid[i] {
			continue
		}
		if r1.GetStart() <= r1.GetEnd() {
			validEnumRanges = append(validEnumRanges, indexedRange{
				lo:      r1.GetStart(),
				hi:      r1.GetEnd(),
				origIdx: i,
			})
		}
	}
	enumRangeIdx := buildInt32RangeIndex(validEnumRanges)
	for i, r1 := range rrs {
		if i < len(le.resRangeValid) && !le.resRangeValid[i] {
			continue
		}
		sp1 := le.nameSpan
		if i < len(le.resRangeSpans) {
			sp1 = le.resRangeSpans[i]
		}
		if r1.GetStart() > r1.GetEnd() {
			cs.addError(low, sp1, CodeReservedRangeInvalid, "Reserved range end number must be greater than start number.")
			continue
		}
		for _, r2 := range enumRangeIdx.overlaps(r1.GetStart(), r1.GetEnd(), i) {
			cs.addError(low, sp1, CodeReservedRangeOverlap, fmt.Sprintf(
				"Reserved range %d to %d overlaps with already-defined range %d to %d.",
				r1.GetStart(), r1.GetEnd(), r2.lo, r2.hi,
			))
		}
	}

	seenResName := make(map[string]bool, len(le.proto.GetReservedName()))
	for i, rn := range le.proto.GetReservedName() {
		sp := le.nameSpan
		if i < len(le.resNameSpans) {
			sp = le.resNameSpans[i]
		}
		if len(rn) > maxReservedNameBytes {
			cs.addError(low, sp, CodeReservedNameInvalid, "Reserved name exceeds maximum length of 65535 bytes.")
		}
		if seenResName[rn] {
			cs.addError(low, sp, CodeReservedConflict, fmt.Sprintf("Reserved name %q is reserved multiple times.", rn))
		}
		seenResName[rn] = true
	}

	firstByNum := make(map[int32]*loweredEnumValue, len(le.values))
	for _, ev := range le.values {
		num := ev.proto.GetNumber()
		name := ev.proto.GetName()
		if seenResName[name] {
			cs.addError(low, ev.nameSpan, CodeReservedConflict, fmt.Sprintf("Enum value %q is using reserved name.", name))
		}
		for range enumRangeIdx.overlaps(num, num, -1) {
			cs.addError(low, ev.numSpan, CodeReservedConflict, fmt.Sprintf(
				"Enum value %q uses reserved number %d.", name, num,
			))
		}
		if prev := firstByNum[num]; prev != nil {
			if !le.explicitAliasOn {
				cs.addError(low, ev.numSpan, CodeEnumAliasDuplicate, fmt.Sprintf(
					"%q uses the same enum value as %q. If this is intended, set 'option allow_alias = true;' to the enum definition.",
					name, prev.proto.GetName(),
				))
			}
		} else {
			firstByNum[num] = ev
		}
	}
}

func (cs *compilerState) validateMessageStructure(low *loweredFile, lm *loweredMessage) {
	if len(lm.fields) > maxFieldsPerMessage {
		cs.addError(low, lm.nameSpan, CodeFieldCountLimit, "Message exceeds maximum field count of 65535.")
	}

	// Reserved ranges `[start, end)` half-open (indexed as closed `[start, end-1]`).
	rrs := lm.proto.GetReservedRange()
	validResRanges := make([]indexedRange, 0, len(rrs))
	for i, r1 := range rrs {
		if i < len(lm.resRangeValid) && !lm.resRangeValid[i] {
			continue
		}
		if r1.GetStart() < r1.GetEnd() {
			validResRanges = append(validResRanges, indexedRange{
				lo:      r1.GetStart(),
				hi:      r1.GetEnd() - 1,
				origIdx: i,
			})
		}
	}
	resRangeIdx := buildInt32RangeIndex(validResRanges)
	for i, r1 := range rrs {
		if i < len(lm.resRangeValid) && !lm.resRangeValid[i] {
			continue
		}
		sp1 := lm.nameSpan
		if i < len(lm.resRangeSpans) {
			sp1 = lm.resRangeSpans[i]
		}
		if r1.GetStart() <= 0 {
			cs.addError(low, sp1, CodeReservedRangeInvalid, "Reserved numbers must be positive integers.")
		}
		if r1.GetStart() >= r1.GetEnd() {
			cs.addError(low, sp1, CodeReservedRangeInvalid, "Reserved range end number must be greater than start number.")
			continue
		}
		for _, r2 := range resRangeIdx.overlaps(r1.GetStart(), r1.GetEnd()-1, i) {
			cs.addError(low, sp1, CodeReservedRangeOverlap, fmt.Sprintf(
				"Reserved range %d to %d overlaps with already-defined range %d to %d.",
				r1.GetStart(), r1.GetEnd()-1, r2.lo, r2.hi,
			))
		}
	}

	seenResName := make(map[string]bool, len(lm.proto.GetReservedName()))
	for i, rn := range lm.proto.GetReservedName() {
		sp := lm.nameSpan
		if i < len(lm.resNameSpans) {
			sp = lm.resNameSpans[i]
		}
		if len(rn) > maxReservedNameBytes {
			cs.addError(low, sp, CodeReservedNameInvalid, "Reserved name exceeds maximum length of 65535 bytes.")
		}
		if seenResName[rn] {
			cs.addError(low, sp, CodeReservedConflict, fmt.Sprintf("Reserved name %q is reserved multiple times.", rn))
		}
		seenResName[rn] = true
	}

	// Extension ranges `[start, end)` half-open (indexed as closed `[start, end-1]`).
	maxExcl := maxNormalRangeExclusive
	if lm.isMessageSetHint {
		maxExcl = maxMessageSetExclusive
	}
	validExtRanges := make([]indexedRange, 0, len(lm.extRanges))
	for i, lxr1 := range lm.extRanges {
		if !lxr1.validSyntax {
			continue
		}
		xr1 := lxr1.proto
		if xr1.GetStart() < xr1.GetEnd() {
			validExtRanges = append(validExtRanges, indexedRange{
				lo:      xr1.GetStart(),
				hi:      xr1.GetEnd() - 1,
				origIdx: i,
			})
		}
	}
	extRangeIdx := buildInt32RangeIndex(validExtRanges)
	for i, lxr1 := range lm.extRanges {
		if !lxr1.validSyntax {
			continue
		}
		xr1 := lxr1.proto
		if xr1.GetStart() <= 0 {
			cs.addError(low, lxr1.span, CodeExtensionRangeInvalid, "Extension numbers must be positive integers.")
		}
		if xr1.GetStart() >= xr1.GetEnd() {
			cs.addError(low, lxr1.span, CodeExtensionRangeInvalid, "Extension range end number must be greater than start number.")
			continue
		}
		if xr1.GetEnd() > maxExcl {
			cs.addError(low, lxr1.span, CodeExtensionRangeInvalid, "Extension numbers cannot be greater than 536870911.")
		}
		for _, r := range resRangeIdx.overlaps(xr1.GetStart(), xr1.GetEnd()-1, -1) {
			cs.addError(low, lxr1.span, CodeExtensionRangeOverlap, fmt.Sprintf(
				"Extension range %d to %d overlaps with reserved range %d to %d.",
				xr1.GetStart(), xr1.GetEnd()-1, r.lo, r.hi,
			))
		}
		for _, xr2 := range extRangeIdx.overlaps(xr1.GetStart(), xr1.GetEnd()-1, i) {
			cs.addError(low, lxr1.span, CodeExtensionRangeOverlap, fmt.Sprintf(
				"Extension range %d to %d overlaps with already-defined range %d to %d.",
				xr1.GetStart(), xr1.GetEnd()-1, xr2.lo, xr2.hi,
			))
		}
	}

	firstByNum := make(map[int32]*loweredField, len(lm.fields))
	for _, lf := range lm.fields {
		num := lf.proto.GetNumber()
		name := lf.proto.GetName()
		if lf.hasValidTag {
			if num <= 0 {
				cs.addError(low, lf.tagSpan, CodeFieldNumberRange, "Field numbers must be positive integers.")
			} else if num > maxNormalFieldNumber {
				cs.addError(low, lf.tagSpan, CodeFieldNumberRange, "Field numbers cannot be greater than 536870911.")
			} else if low.lf.IsDirectInput && num >= reservedImplRangeStart && num <= reservedImplRangeEnd {
				cs.addError(low, lf.tagSpan, CodeFieldNumberReservedImpl, "Field numbers 19000 through 19999 are reserved for the protocol buffer library implementation.")
			}
		}

		if seenResName[name] {
			cs.addError(low, lf.nameSpan, CodeReservedConflict, fmt.Sprintf("Field %q uses reserved name.", name))
		}
		if lf.hasValidTag && num > 0 {
			for range resRangeIdx.overlaps(num, num, -1) {
				cs.addError(low, lf.tagSpan, CodeReservedConflict, fmt.Sprintf("Field %q uses reserved number %d.", name, num))
			}
			for _, xr := range extRangeIdx.overlaps(num, num, -1) {
				cs.addError(low, lf.tagSpan, CodeExtensionRangeOverlap, fmt.Sprintf(
					"Extension range %d to %d includes field %q (%d).",
					xr.lo, xr.hi, name, num,
				))
			}
			if prev := firstByNum[num]; prev != nil {
				cs.addError(low, lf.tagSpan, CodeFieldNumberDuplicate, fmt.Sprintf(
					"Field number %d has already been used in %q by field %q.",
					num, lm.fullName, prev.proto.GetName(),
				))
			} else {
				firstByNum[num] = lf
			}
		}

		if low.ed == edition.Proto3 && lf.proto.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REQUIRED {
			cs.addError(low, lf.nameSpan, CodeProto3Restriction, "Required fields are not allowed in proto3.")
		}
	}
}

func (cs *compilerState) crossLinkField(low *loweredFile, lf *loweredField) {
	fdp := lf.proto

	// 1. Resolve extension `extendee` (`LookupAll` — unrestricted mode!).
	if lf.isExtension {
		rawExt := fdp.GetExtendee()
		res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, rawExt, lf.lookupAnchor, LookupAll, false)
		switch res.Status {
		case LookupOK:
			if res.Symbol.Kind != SymbolMessage {
				cs.addError(low, lf.extendeeSpan, CodeSymbolNotMessage, fmt.Sprintf("%q is not a message type.", rawExt))
			} else {
				fdp.Extendee = proto.String("." + string(res.Symbol.FullName))
				extendeeMsg := cs.msgsByFull[res.Symbol.FullName]
				lf.extendeeMsg = extendeeMsg
				cs.validateExtensionAgainstExtendee(low, lf, res.Symbol.FullName, extendeeMsg)
			}
		default:
			cs.reportLookupFailure(low, lf.extendeeSpan, rawExt, res)
		}
	}

	// 2. Resolve field/map-key/map-value `type_name` (`LookupTypes` — type-only mode!).
	if lf.isMapEntryPart && fdp.GetNumber() == 1 && fdp.Type == nil && fdp.GetTypeName() != "" {
		res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, fdp.GetTypeName(), lf.lookupAnchor, LookupTypes, false)
		if res.Status == LookupOK && res.Symbol.Kind == SymbolEnum {
			cs.addError(low, lf.typeRefSpan, CodeMapKeyInvalid, "Key in map fields cannot be enum types.")
		} else {
			cs.addError(low, lf.typeRefSpan, CodeMapKeyInvalid, "Key in map fields cannot be float/double, bytes or message types.")
		}
		fdp.Type = descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()
		fdp.TypeName = nil
	} else if fdp.Type == nil || fdp.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE || fdp.GetType() == descriptorpb.FieldDescriptorProto_TYPE_GROUP || fdp.GetType() == descriptorpb.FieldDescriptorProto_TYPE_ENUM {
		if lf.isMap {
			lf.resolvedMsg = cs.msgsByFull[protoreflect.FullName(strings.TrimPrefix(fdp.GetTypeName(), "."))]
		} else if rawType := fdp.GetTypeName(); rawType != "" {
			res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, rawType, lf.lookupAnchor, LookupTypes, false)
			switch res.Status {
			case LookupOK:
				switch res.Symbol.Kind {
				case SymbolMessage:
					if fdp.Type == nil || fdp.GetType() != descriptorpb.FieldDescriptorProto_TYPE_GROUP {
						fdp.Type = descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum()
					}
					fdp.TypeName = proto.String("." + string(res.Symbol.FullName))
					lf.resolvedMsg = cs.msgsByFull[res.Symbol.FullName]
					if res.Symbol.IsMapEntry {
						cs.reportDirectMapEntryUse(low, lf, res.Symbol)
					}
				case SymbolEnum:
					fdp.Type = descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum()
					fdp.TypeName = proto.String("." + string(res.Symbol.FullName))
					lf.resolvedEnum = cs.enumsByFull[res.Symbol.FullName]
					if lf.isMapEntryPart && fdp.GetNumber() == 2 && lf.resolvedEnum != nil {
						if len(lf.resolvedEnum.values) > 0 && lf.resolvedEnum.values[0].proto.GetNumber() != 0 {
							cs.addError(low, lf.typeRefSpan, CodeMapEnumZero, "Enum value in map must define 0 as the first value.")
						}
					}
				default:
					cs.addError(low, lf.typeRefSpan, CodeSymbolNotType, fmt.Sprintf("%q is not a type.", rawType))
				}
			default:
				cs.reportLookupFailure(low, lf.typeRefSpan, rawType, res)
			}
		}
	}

	// 3. Populate & validate `json_name`.
	defaultJSON := descriptor.DefaultJSONName(fdp.GetName())
	if lf.hasCustomJSON {
		custom := fdp.GetJsonName()
		if strings.IndexByte(custom, 0) >= 0 {
			cs.addError(low, lf.jsonSpan, CodeJSONNameInvalid, "json_name cannot have embedded null characters.")
		}
		if lf.isExtension && custom != defaultJSON {
			cs.addError(low, lf.jsonSpan, CodeJSONNameInvalid, "option json_name is not allowed on extension fields.")
		}
		if !lf.isExtension && custom != defaultJSON && len(custom) >= 2 && custom[0] == '[' && custom[len(custom)-1] == ']' {
			cs.addError(low, lf.jsonSpan, CodeJSONNameInvalid, fmt.Sprintf(
				"The custom JSON name of field %q (%q) is invalid: JSON names may not start with '[' and end with ']'.",
				fdp.GetName(), custom,
			))
		}
	} else if fdp.JsonName == nil {
		fdp.JsonName = proto.String(defaultJSON)
	}

	// 4. Validate and canonicalize `[default = ...]` pseudo-option.
	if lf.hasDefaultElem {
		cs.evaluateFieldDefault(low, lf)
	}
}

func (cs *compilerState) validateExtensionAgainstExtendee(
	low *loweredFile,
	lf *loweredField,
	extendeeFullName protoreflect.FullName,
	extendeeMsg *loweredMessage,
) {
	num := lf.proto.GetNumber()
	if lf.hasValidTag {
		if num <= 0 {
			cs.addError(low, lf.tagSpan, CodeFieldNumberRange, "Field numbers must be positive integers.")
		} else if low.lf.IsDirectInput && num >= reservedImplRangeStart && num <= reservedImplRangeEnd {
			cs.addError(low, lf.tagSpan, CodeFieldNumberReservedImpl, "Field numbers 19000 through 19999 are reserved for the protocol buffer library implementation.")
		}
	}

	if lf.proto.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REQUIRED {
		cs.addError(low, lf.nameSpan, CodeExtensionConstraint, fmt.Sprintf("The extension %s cannot be required.", lf.fullName))
	}

	if low.ed == edition.Proto3 && !isDescriptorOptionExtendee(extendeeFullName) {
		cs.addError(low, lf.extendeeSpan, CodeProto3Restriction, "Extensions in proto3 are only allowed for defining options.")
	}

	if extendeeMsg != nil && lf.hasValidTag && num > 0 {
		inRange := false
		for _, lxr := range extendeeMsg.extRanges {
			if !lxr.validSyntax {
				continue
			}
			xr := lxr.proto
			if num >= xr.GetStart() && num < xr.GetEnd() {
				inRange = true
				break
			}
		}
		if !inRange {
			cs.addError(low, lf.tagSpan, CodeExtensionNumberOutBounds, fmt.Sprintf(
				"%q does not declare %d as an extension number.",
				extendeeFullName, num,
			))
		}
	}

	if lf.hasValidTag && num > 0 {
		extSym := cs.syms.lookupByFullNamePtr(lf.fullName)
		if prev := cs.syms.registerExtensionNumber(extendeeFullName, num, extSym); prev != nil && extSym != nil {
			msg := fmt.Sprintf(
				"Extension number %d has already been used in %q by extension %q defined in %s.",
				num, extendeeFullName, prev.FullName, prev.File,
			)
			lbl := diag.Label{File: prev.File, Span: prev.NameSpan, Message: "previous extension here"}
			if prev.File == low.lf.Path {
				cs.addError(low, lf.tagSpan, CodeExtensionDuplicate, msg, lbl)
			} else {
				cs.addWarning(low, lf.tagSpan, CodeExtensionDuplicate, msg, lbl)
			}
		}
	}
}

func (cs *compilerState) reportDirectMapEntryUse(low *loweredFile, lf *loweredField, mapSym *Symbol) {
	msg := fmt.Sprintf("%s is a synthetic MapEntry message type, which is not allowed to be used as a field type.", mapSym.FullName)
	if mapSym.Parent != "" {
		alt := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, mapSym.Name, mapSym.Parent, LookupTypes, false)
		if alt.Status == LookupOK && alt.Symbol != nil && alt.Symbol.FullName != mapSym.FullName && alt.Symbol.Kind == SymbolMessage {
			msg += fmt.Sprintf(" Maybe you meant \".%s\"?", alt.Symbol.FullName)
		}
	}
	cs.addError(low, lf.typeRefSpan, CodeMapEntryDirectUse, msg)
}

func (cs *compilerState) crossLinkMethod(low *loweredFile, lm *loweredMethod) {
	linkEndpoint := func(raw string, sp span.Span, setField func(string)) *loweredMessage {
		if raw == "" {
			return nil
		}
		res := cs.syms.lookup(low.lf.Path, low.lf.RuntimeDeps, low.lf.OptionDeps, raw, lm.lookupAnchor, LookupAll, false)
		switch res.Status {
		case LookupOK:
			if res.Symbol.Kind != SymbolMessage {
				cs.addError(low, sp, CodeSymbolNotMessage, fmt.Sprintf("%q is not a message type.", raw))
				return nil
			}
			setField("." + string(res.Symbol.FullName))
			return cs.msgsByFull[res.Symbol.FullName]
		default:
			cs.reportLookupFailure(low, sp, raw, res)
			return nil
		}
	}
	lm.resolvedIn = linkEndpoint(lm.proto.GetInputType(), lm.inSpan, func(s string) { lm.proto.InputType = proto.String(s) })
	lm.resolvedOut = linkEndpoint(lm.proto.GetOutputType(), lm.outSpan, func(s string) { lm.proto.OutputType = proto.String(s) })
}

func (cs *compilerState) reportLookupFailure(low *loweredFile, sp span.Span, raw string, res LookupResult) {
	trimmed := strings.TrimPrefix(raw, ".")
	switch res.Status {
	case LookupNotImported:
		symName := trimmed
		if res.Unimported != nil && res.Unimported.FullName != "" {
			symName = string(res.Unimported.FullName)
		}
		cs.addError(low, sp, CodeSymbolNotImported, fmt.Sprintf(
			"%q seems to be defined in %q, which is not imported by %q. To use it here, please add the necessary import.",
			symName, res.Unimported.File, low.lf.Path,
		))
	case LookupShadowedAggregate:
		cs.addError(low, sp, CodeSymbolShadowed, fmt.Sprintf(
			"%q is resolved to %q, which is not defined. The innermost scope is searched first in name resolution. Consider using a leading '.'(i.e., \".%s\") to start from the outermost scope.",
			raw, res.ResolvedName, trimmed,
		))
	default:
		cs.addError(low, sp, CodeSymbolUndefined, fmt.Sprintf("%q is not defined.", trimmed))
	}
}

func (cs *compilerState) evaluateFieldDefault(low *loweredFile, lf *loweredField) {
	fdp := lf.proto
	if fdp.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED || lf.isMap {
		cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Repeated fields can't have default values.")
		return
	}
	if low.ed == edition.Proto3 {
		cs.addError(low, lf.defaultSpan, CodeProto3Restriction, "Explicit default values are not allowed in proto3.")
		return
	}
	if fdp.Type == nil {
		// Unresolved user-defined type (`fdp.GetType()` would return Proto2
		// default `TYPE_DOUBLE`); crossLinkField already reported the type error.
		return
	}
	tp := fdp.GetType()
	if tp == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE || tp == descriptorpb.FieldDescriptorProto_TYPE_GROUP {
		cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Messages can't have default values.")
		return
	}

	val := lf.defaultElem
	switch tp {
	case descriptorpb.FieldDescriptorProto_TYPE_BOOL:
		tok, ok := val.AsToken()
		if !ok || tok.Kind() != token.KindIdent || (tok.Text() != "true" && tok.Text() != "false") {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Expected \"true\" or \"false\".")
			return
		}
		fdp.DefaultValue = proto.String(tok.Text())

	case descriptorpb.FieldDescriptorProto_TYPE_INT32,
		descriptorpb.FieldDescriptorProto_TYPE_SINT32,
		descriptorpb.FieldDescriptorProto_TYPE_SFIXED32:
		v, ok := parseDefaultSignedInt(val, 32)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid int32 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatInt(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_INT64,
		descriptorpb.FieldDescriptorProto_TYPE_SINT64,
		descriptorpb.FieldDescriptorProto_TYPE_SFIXED64:
		v, ok := parseDefaultSignedInt(val, 64)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid int64 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatInt(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_UINT32,
		descriptorpb.FieldDescriptorProto_TYPE_FIXED32:
		v, negErr, ok := parseDefaultUnsignedInt(val, math.MaxUint32)
		if negErr {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Unsigned field can't have negative default value.")
			return
		}
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid uint32 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatUint(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_UINT64,
		descriptorpb.FieldDescriptorProto_TYPE_FIXED64:
		v, negErr, ok := parseDefaultUnsignedInt(val, math.MaxUint64)
		if negErr {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Unsigned field can't have negative default value.")
			return
		}
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid uint64 default value.")
			return
		}
		fdp.DefaultValue = proto.String(strconv.FormatUint(v, 10))

	case descriptorpb.FieldDescriptorProto_TYPE_FLOAT:
		f, ok := parseDefaultFloat(val)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid float default value.")
			return
		}
		f32 := token.NarrowFloat32(f)
		fdp.DefaultValue = proto.String(descriptor.FormatDefaultValue(protoreflect.ValueOfFloat32(f32), nil, protoreflect.FloatKind))

	case descriptorpb.FieldDescriptorProto_TYPE_DOUBLE:
		f, ok := parseDefaultFloat(val)
		if !ok {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid double default value.")
			return
		}
		fdp.DefaultValue = proto.String(descriptor.FormatDefaultValue(protoreflect.ValueOfFloat64(f), nil, protoreflect.DoubleKind))

	case descriptorpb.FieldDescriptorProto_TYPE_STRING:
		nd, ok := val.AsNode()
		if !ok || nd.Kind() != cst.KindStringLiteral {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Expected string for default value.")
			return
		}
		sl, _ := syntax.CastStringLiteral(nd)
		unq, uOK := sl.Unescaped()
		if !uOK {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid string default value.")
			return
		}
		fdp.DefaultValue = proto.String(unq)

	case descriptorpb.FieldDescriptorProto_TYPE_BYTES:
		nd, ok := val.AsNode()
		if !ok || nd.Kind() != cst.KindStringLiteral {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Expected string for bytes default value.")
			return
		}
		sl, _ := syntax.CastStringLiteral(nd)
		unq, uOK := sl.Unescaped()
		if !uOK {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Invalid bytes default value.")
			return
		}
		fdp.DefaultValue = proto.String(token.CEscapeBytes([]byte(unq)))

	case descriptorpb.FieldDescriptorProto_TYPE_ENUM:
		tok, ok := val.AsToken()
		if !ok || tok.Kind() != token.KindIdent {
			cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, "Default value for an enum field must be an identifier.")
			return
		}
		id := tok.Text()
		if lf.resolvedEnum != nil {
			evSym := cs.syms.lookupEnumValuePtr(lf.resolvedEnum.fullName, id)
			if evSym == nil {
				cs.addError(low, lf.defaultSpan, CodeDefaultInvalid, fmt.Sprintf(
					"Enum type %q has no value named %q.",
					lf.resolvedEnum.fullName, id,
				))
				return
			}
			cs.syms.recordReference(low.lf.Path, evSym)
		}
		fdp.DefaultValue = proto.String(id)
	}
}

func parseDefaultSignedInt(el cst.Element, bits int) (int64, bool) {
	neg := false
	var tok cst.Token
	if t, ok := el.AsToken(); ok {
		tok = t
	} else if nd, ok := el.AsNode(); ok {
		sn, sOK := syntax.CastSignedNumber(nd)
		if !sOK {
			return 0, false
		}
		_, neg = sn.Minus()
		var lOK bool
		tok, lOK = sn.Literal()
		if !lOK {
			return 0, false
		}
	}
	if tok.Kind() != token.KindInt {
		return 0, false
	}
	raw := tok.Text()
	if raw == "" || raw == "0x" || raw == "0X" {
		return 0, false
	}
	var maxMag uint64
	if bits == 32 {
		if neg {
			maxMag = 1 << 31
		} else {
			maxMag = (1 << 31) - 1
		}
	} else {
		if neg {
			maxMag = 1 << 63
		} else {
			maxMag = (1 << 63) - 1
		}
	}
	u, ok := token.ParseUintLiteral(raw, maxMag)
	if !ok {
		return 0, false
	}
	if neg {
		return -int64(u), true
	}
	return int64(u), true
}

func parseDefaultUnsignedInt(el cst.Element, maxVal uint64) (val uint64, negErr bool, ok bool) {
	if nd, nOK := el.AsNode(); nOK {
		if sn, sOK := syntax.CastSignedNumber(nd); sOK {
			if _, hasMinus := sn.Minus(); hasMinus {
				return 0, true, false
			}
		}
		return 0, false, false
	}
	tok, tOK := el.AsToken()
	if !tOK || tok.Kind() != token.KindInt {
		return 0, false, false
	}
	raw := tok.Text()
	if raw == "" || raw == "0x" || raw == "0X" {
		return 0, false, false
	}
	u, uOK := token.ParseUintLiteral(raw, maxVal)
	return u, false, uOK
}

func parseDefaultFloat(el cst.Element) (float64, bool) {
	neg := false
	var tok cst.Token
	if t, ok := el.AsToken(); ok {
		tok = t
	} else if nd, ok := el.AsNode(); ok {
		sn, sOK := syntax.CastSignedNumber(nd)
		if !sOK {
			return 0, false
		}
		_, neg = sn.Minus()
		var lOK bool
		tok, lOK = sn.Literal()
		if !lOK {
			return 0, false
		}
	} else {
		return 0, false
	}

	switch tok.Kind() {
	case token.KindIdent:
		switch tok.Text() {
		case "inf":
			if neg {
				return math.Inf(-1), true
			}
			return math.Inf(1), true
		case "nan":
			return math.NaN(), true
		default:
			return 0, false
		}
	case token.KindInt:
		raw := tok.Text()
		if raw == "" || raw == "0x" || raw == "0X" {
			return 0, false
		}
		if u, uOK := token.ParseUintLiteral(raw, math.MaxUint64); uOK {
			f := float64(u)
			if neg {
				f = -f
			}
			return f, true
		}
		if token.IntBase(raw) == 10 {
			f, fOK := token.ParseFloatLiteral(raw)
			if !fOK {
				return 0, false
			}
			if neg {
				f = -f
			}
			return f, true
		}
		return 0, false
	case token.KindFloat:
		raw := tok.Text()
		if len(raw) == 0 {
			return 0, false
		}
		last := raw[len(raw)-1]
		if last == 'f' || last == 'F' || last == 'e' || last == 'E' || last == '+' || last == '-' {
			return 0, false
		}
		f, fOK := token.ParseFloatLiteral(raw)
		if !fOK {
			return 0, false
		}
		if neg {
			f = -f
		}
		return f, true
	default:
		return 0, false
	}
}

func applyTypeRefToFieldProto(mode syntax.SyntaxMode, tr syntax.TypeRef, fdp *descriptorpb.FieldDescriptorProto) {
	if sc, ok := tr.Scalar(mode); ok {
		fdp.Type = descriptorpb.FieldDescriptorProto_Type(sc).Enum()
		return
	}
	fdp.TypeName = proto.String(tr.Text())
}

func mapEntryName(fieldName string) string {
	var b strings.Builder
	b.Grow(len(fieldName) + 5)
	capNext := true
	for i := 0; i < len(fieldName); i++ {
		c := fieldName[i]
		if c == '_' {
			capNext = true
			continue
		}
		if capNext {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			b.WriteByte(c)
			capNext = false
		} else {
			b.WriteByte(c)
		}
	}
	b.WriteString("Entry")
	return b.String()
}

func joinFullName(scope protoreflect.FullName, name string) protoreflect.FullName {
	if scope == "" {
		return protoreflect.FullName(name)
	}
	if name == "" {
		return scope
	}
	return scope.Append(protoreflect.Name(name))
}

// scopeAnchor constructs a relativeTo lookup anchor under scope so that
// SymbolTable.Lookup always chops the final segment and probes scope first,
// even when declName is empty in an incomplete in-editor declaration.
func scopeAnchor(scope protoreflect.FullName, declName string) protoreflect.FullName {
	leaf := declName
	if leaf == "" {
		leaf = "dummy"
	}
	if scope == "" {
		return protoreflect.FullName(leaf)
	}
	return scope.Append(protoreflect.Name(leaf))
}
