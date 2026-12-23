package compile

import (
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// PackageVisit describes a top-level package declaration in a .proto CST,
// preserving valid leading identifier segments even when a trailing dot is
// incomplete in an in-editor buffer.
type PackageVisit struct {
	Decl         syntax.PackageDecl
	Name         protoreflect.FullName
	HasName      bool
	DeclSpan     span.Span
	NameSpan     span.Span
	SegmentSpans []span.Span
}

// ForEachPackage visits every top-level PackageDecl in tree in source order.
func ForEachPackage(tree *syntax.Tree, visit func(PackageVisit)) {
	if tree == nil || visit == nil {
		return
	}
	forEachPackageInFile(tree.View(), visit)
}

func forEachPackageInFile(fv syntax.File, visit func(PackageVisit)) {
	for pd := range fv.Packages() {
		visit(buildPackageVisit(pd))
	}
}

// EffectivePackage returns the qualified package name of the first top-level
// PackageDecl in tree that carries at least one valid identifier segment, or
// "" when the file declares no named package.
func EffectivePackage(tree *syntax.Tree) protoreflect.FullName {
	if tree == nil {
		return ""
	}
	return effectivePackageInFile(tree.View())
}

func effectivePackageInFile(fv syntax.File) protoreflect.FullName {
	for pd := range fv.Packages() {
		if pv := buildPackageVisit(pd); pv.HasName {
			return pv.Name
		}
	}
	return ""
}

func buildPackageVisit(pd syntax.PackageDecl) PackageVisit {
	pv := PackageVisit{
		Decl:     pd,
		DeclSpan: pd.Node().Span(),
	}
	q, ok := pd.Name()
	if !ok {
		return pv
	}
	var b strings.Builder
	var segSpans []span.Span
	for seg := range q.Segments() {
		if len(segSpans) > 0 {
			b.WriteByte('.')
		}
		b.WriteString(seg.Text())
		segSpans = append(segSpans, seg.Span())
	}
	if len(segSpans) == 0 {
		return pv
	}
	pv.Name = protoreflect.FullName(b.String())
	pv.HasName = true
	pv.NameSpan = span.Span{
		Start: segSpans[0].Start,
		End:   segSpans[len(segSpans)-1].End,
	}
	pv.SegmentSpans = segSpans
	return pv
}

// HasDeprecatedOption reports whether any direct KindOptionDecl or
// KindCompactOptions child of n sets single-part unparenthesized
// `deprecated = true` with a boolean identifier literal token.
func HasDeprecatedOption(n cst.Node) bool {
	if n.IsZero() {
		return false
	}
	for ch := range n.ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			if isStandardBoolTrueOptionDecl(od, "deprecated") {
				return true
			}
		case cst.KindCompactOptions:
			co, _ := syntax.CastCompactOptions(ch)
			for entry := range co.Entries() {
				name, _ := entry.Name()
				val, _ := entry.ValueElement()
				if isSingleUnparenthesizedOptionName(name, "deprecated") && isTrueTokenElement(val) {
					return true
				}
			}
		}
	}
	return false
}

func isStandardBoolTrueOptionDecl(od syntax.OptionDecl, want string) bool {
	name, _ := od.Name()
	val, _ := od.ValueElement()
	return isSingleUnparenthesizedOptionName(name, want) && isTrueTokenElement(val)
}

func isSingleUnparenthesizedOptionName(oname syntax.OptionName, want string) bool {
	matched := false
	for part := range oname.Parts() {
		if matched || part.IsExtension() || part.Text() != want {
			return false
		}
		matched = true
	}
	return matched
}

func isTrueTokenElement(el cst.Element) bool {
	tok, _ := el.AsToken()
	return tok.Kind() == token.KindIdent && tok.Text() == "true"
}

// OneofMemberContext identifies the enclosing OneofDecl and its 0-based
// declaration index within the parent message or group body.
type OneofMemberContext struct {
	Decl  syntax.OneofDecl
	Index int32
}

// MessageMemberVisitor receives direct structural members of a MessageDecl or
// GroupDecl body in source order, folding direct OneofDecl option, field, and
// group members while leaving nested MessageDecl and GroupDecl recursion to
// the caller.
type MessageMemberVisitor struct {
	OnOption      func(syntax.OptionDecl)
	OnField       func(syntax.FieldDecl, *OneofMemberContext)
	OnGroup       func(syntax.GroupDecl, *OneofMemberContext)
	EnterOneof    func(syntax.OneofDecl, int32) bool
	OnOneofOption func(syntax.OptionDecl, OneofMemberContext)
	LeaveOneof    func(syntax.OneofDecl, int32)
	OnExtensions  func(syntax.ExtensionsDecl)
	OnReserved    func(syntax.ReservedDecl)
	OnMessage     func(syntax.MessageDecl)
	OnEnum        func(syntax.EnumDecl)
	OnExtend      func(syntax.ExtendDecl)
}

// WalkMessageMembers dispatches direct members of body (a MessageDecl or
// GroupDecl CST node) in source order, folding OneofDecl children with their
// 0-based OneofMemberContext without recursing into nested message or group
// bodies.
func WalkMessageMembers(body cst.Node, v MessageMemberVisitor) {
	if body.IsZero() {
		return
	}
	var oneofIdx int32
	for ch := range body.ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			if v.OnOption != nil {
				od, _ := syntax.CastOptionDecl(ch)
				v.OnOption(od)
			}
		case cst.KindFieldDecl:
			if v.OnField != nil {
				fd, _ := syntax.CastFieldDecl(ch)
				v.OnField(fd, nil)
			}
		case cst.KindGroupDecl:
			if v.OnGroup != nil {
				gd, _ := syntax.CastGroupDecl(ch)
				v.OnGroup(gd, nil)
			}
		case cst.KindOneofDecl:
			od, _ := syntax.CastOneofDecl(ch)
			idx := oneofIdx
			oneofIdx++
			if v.EnterOneof != nil && !v.EnterOneof(od, idx) {
				continue
			}
			ctx := OneofMemberContext{Decl: od, Index: idx}
			for och := range od.Node().ChildNodes() {
				switch och.Kind() {
				case cst.KindOptionDecl:
					if v.OnOneofOption != nil {
						opt, _ := syntax.CastOptionDecl(och)
						v.OnOneofOption(opt, ctx)
					}
				case cst.KindFieldDecl:
					if v.OnField != nil {
						fd, _ := syntax.CastFieldDecl(och)
						v.OnField(fd, &ctx)
					}
				case cst.KindGroupDecl:
					if v.OnGroup != nil {
						gd, _ := syntax.CastGroupDecl(och)
						v.OnGroup(gd, &ctx)
					}
				}
			}
			if v.LeaveOneof != nil {
				v.LeaveOneof(od, idx)
			}
		case cst.KindExtensionsDecl:
			if v.OnExtensions != nil {
				xd, _ := syntax.CastExtensionsDecl(ch)
				v.OnExtensions(xd)
			}
		case cst.KindReservedDecl:
			if v.OnReserved != nil {
				rd, _ := syntax.CastReservedDecl(ch)
				v.OnReserved(rd)
			}
		case cst.KindMessageDecl:
			if v.OnMessage != nil {
				md, _ := syntax.CastMessageDecl(ch)
				v.OnMessage(md)
			}
		case cst.KindEnumDecl:
			if v.OnEnum != nil {
				ed, _ := syntax.CastEnumDecl(ch)
				v.OnEnum(ed)
			}
		case cst.KindExtendDecl:
			if v.OnExtend != nil {
				xd, _ := syntax.CastExtendDecl(ch)
				v.OnExtend(xd)
			}
		}
	}
}

// EnumMemberVisitor receives direct structural members of an EnumDecl in
// source order.
type EnumMemberVisitor struct {
	OnOption   func(syntax.OptionDecl)
	OnValue    func(syntax.EnumValueDecl)
	OnReserved func(syntax.ReservedDecl)
}

// WalkEnumMembers dispatches direct option, enum-value, and reserved members
// of ed in source order.
func WalkEnumMembers(ed syntax.EnumDecl, v EnumMemberVisitor) {
	if ed.IsZero() {
		return
	}
	for ch := range ed.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			if v.OnOption != nil {
				od, _ := syntax.CastOptionDecl(ch)
				v.OnOption(od)
			}
		case cst.KindEnumValueDecl:
			if v.OnValue != nil {
				ev, _ := syntax.CastEnumValueDecl(ch)
				v.OnValue(ev)
			}
		case cst.KindReservedDecl:
			if v.OnReserved != nil {
				rd, _ := syntax.CastReservedDecl(ch)
				v.OnReserved(rd)
			}
		}
	}
}

// ServiceMemberVisitor receives direct structural members of a ServiceDecl in
// source order.
type ServiceMemberVisitor struct {
	OnOption func(syntax.OptionDecl)
	OnMethod func(syntax.MethodDecl)
}

// WalkServiceMembers dispatches direct option and RPC method members of sd in
// source order.
func WalkServiceMembers(sd syntax.ServiceDecl, v ServiceMemberVisitor) {
	if sd.IsZero() {
		return
	}
	for ch := range sd.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			if v.OnOption != nil {
				od, _ := syntax.CastOptionDecl(ch)
				v.OnOption(od)
			}
		case cst.KindMethodDecl:
			if v.OnMethod != nil {
				md, _ := syntax.CastMethodDecl(ch)
				v.OnMethod(md)
			}
		}
	}
}

// ExtendMemberVisitor receives direct extension field and group members of an
// ExtendDecl in source order.
type ExtendMemberVisitor struct {
	OnField func(syntax.FieldDecl)
	OnGroup func(syntax.GroupDecl)
}

// WalkExtendMembers dispatches direct field and group members of xd in source
// order.
func WalkExtendMembers(xd syntax.ExtendDecl, v ExtendMemberVisitor) {
	if xd.IsZero() {
		return
	}
	for ch := range xd.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindFieldDecl:
			if v.OnField != nil {
				fd, _ := syntax.CastFieldDecl(ch)
				v.OnField(fd)
			}
		case cst.KindGroupDecl:
			if v.OnGroup != nil {
				gd, _ := syntax.CastGroupDecl(ch)
				v.OnGroup(gd)
			}
		}
	}
}

// MessageVisit carries precomputed lexical scope, qualified name, lookup
// anchor, and 1-based nesting depth for a MessageDecl visited by WalkFile.
type MessageVisit struct {
	Decl        syntax.MessageDecl
	Name        string
	HasName     bool
	Span        span.Span
	NameSpan    span.Span
	ParentScope protoreflect.FullName
	FullName    protoreflect.FullName
	Anchor      protoreflect.FullName
	Depth       int
}

// GroupVisit carries precomputed dual field and message names, lexical scopes,
// lookup anchors, and 1-based nesting depth for a Proto2 GroupDecl visited by
// WalkFile.
type GroupVisit struct {
	Decl            syntax.GroupDecl
	Name            string
	HasName         bool
	Span            span.Span
	NameSpan        span.Span
	FieldName       string
	LexicalScope    protoreflect.FullName
	FieldFullName   protoreflect.FullName
	MessageFullName protoreflect.FullName
	FieldKind       SymbolKind
	IsExtension     bool
	Oneof           *OneofMemberContext
	FieldAnchor     protoreflect.FullName
	MessageAnchor   protoreflect.FullName
	Depth           int
}

// OneofVisit carries precomputed 0-based index, lexical scope, qualified name,
// and lookup anchor for a OneofDecl visited by WalkFile.
type OneofVisit struct {
	Decl        syntax.OneofDecl
	Name        string
	HasName     bool
	Index       int32
	Span        span.Span
	NameSpan    span.Span
	ParentScope protoreflect.FullName
	FullName    protoreflect.FullName
	Anchor      protoreflect.FullName
}

// EnumVisit carries precomputed lexical scope, qualified name, and lookup
// anchor for an EnumDecl visited by WalkFile.
type EnumVisit struct {
	Decl        syntax.EnumDecl
	Name        string
	HasName     bool
	Span        span.Span
	NameSpan    span.Span
	ParentScope protoreflect.FullName
	FullName    protoreflect.FullName
	Anchor      protoreflect.FullName
}

// ExtendVisit carries the enclosing lexical scope and lookup anchor for an
// ExtendDecl visited by WalkFile.
type ExtendVisit struct {
	Decl         syntax.ExtendDecl
	Span         span.Span
	LexicalScope protoreflect.FullName
	Anchor       protoreflect.FullName
}

// ServiceVisit carries precomputed package scope, qualified name, and lookup
// anchor for a ServiceDecl visited by WalkFile.
type ServiceVisit struct {
	Decl     syntax.ServiceDecl
	Name     string
	HasName  bool
	Span     span.Span
	NameSpan span.Span
	Package  protoreflect.FullName
	FullName protoreflect.FullName
	Anchor   protoreflect.FullName
}

// FieldVisit carries precomputed lexical scope, qualified name, symbol kind,
// optional oneof context, and lookup anchor for a regular, map, oneof, or
// extension FieldDecl visited by WalkFile.
type FieldVisit struct {
	Decl         syntax.FieldDecl
	Name         string
	HasName      bool
	Span         span.Span
	NameSpan     span.Span
	LexicalScope protoreflect.FullName
	FullName     protoreflect.FullName
	Kind         SymbolKind
	IsExtension  bool
	Oneof        *OneofMemberContext
	Anchor       protoreflect.FullName
}

// EnumValueVisit carries C++ sibling-scoped Parent, FullName, and Anchor
// alongside the enclosing EnumParent for an EnumValueDecl visited by WalkFile.
type EnumValueVisit struct {
	Decl       syntax.EnumValueDecl
	Name       string
	HasName    bool
	Span       span.Span
	NameSpan   span.Span
	Parent     protoreflect.FullName
	EnumParent protoreflect.FullName
	FullName   protoreflect.FullName
	Anchor     protoreflect.FullName
}

// MethodVisit carries precomputed enclosing service full name, qualified
// method name, and lookup anchor for a MethodDecl visited by WalkFile.
type MethodVisit struct {
	Decl            syntax.MethodDecl
	Name            string
	HasName         bool
	Span            span.Span
	NameSpan        span.Span
	ServiceFullName protoreflect.FullName
	FullName        protoreflect.FullName
	Anchor          protoreflect.FullName
}

// OptionDeclVisit describes an option statement (`option ... = ...`) together
// with its target google.protobuf.*Options message name and lexical lookup
// anchor.
type OptionDeclVisit struct {
	Decl          syntax.OptionDecl
	TargetOptions string
	Anchor        protoreflect.FullName
}

// CompactOptionsVisit describes a bracketed `[...]` option list together with
// its target google.protobuf.*Options message name, lexical lookup anchor, and
// owning FieldDecl when attached to a FieldDecl.
type CompactOptionsVisit struct {
	Options       syntax.CompactOptions
	TargetOptions string
	Anchor        protoreflect.FullName
	Field         *syntax.FieldDecl
}

// FileVisitor configures callbacks invoked during a scoped recursive WalkFile
// traversal. Nil callbacks are skipped, and nil Enter* callbacks default to
// descending into the container body.
type FileVisitor struct {
	OnPackage         func(PackageVisit)
	OnImport          func(syntax.ImportDecl)
	EnterMessage      func(MessageVisit) bool
	LeaveMessage      func(MessageVisit)
	EnterGroup        func(GroupVisit) bool
	LeaveGroup        func(GroupVisit)
	EnterOneof        func(OneofVisit) bool
	LeaveOneof        func(OneofVisit)
	EnterEnum         func(EnumVisit) bool
	LeaveEnum         func(EnumVisit)
	EnterExtend       func(ExtendVisit) bool
	LeaveExtend       func(ExtendVisit)
	EnterService      func(ServiceVisit) bool
	LeaveService      func(ServiceVisit)
	OnField           func(FieldVisit)
	OnExtensions      func(syntax.ExtensionsDecl, protoreflect.FullName)
	OnMessageReserved func(syntax.ReservedDecl, protoreflect.FullName)
	OnEnumReserved    func(syntax.ReservedDecl, protoreflect.FullName)
	OnEnumValue       func(EnumValueVisit)
	OnMethod          func(MethodVisit)
	OnOptionDecl      func(OptionDeclVisit)
	OnCompactOptions  func(CompactOptionsVisit)
}

// WalkFile traverses tree in source order, computing C++ sibling enum-value
// scopes, dual Proto2 group names and anchors, and option target descriptors
// on top of ForEachPackage and the shallow Walk*Members walkers.
func WalkFile(tree *syntax.Tree, v *FileVisitor) {
	if tree == nil || v == nil {
		return
	}
	pkg := EffectivePackage(tree)
	ForEachPackage(tree, v.OnPackage)

	fv := tree.View()
	if v.OnImport != nil {
		for imp := range fv.Imports() {
			v.OnImport(imp)
		}
	}

	w := fileWalker{v: v}
	fileAnchor := descriptor.ScopeAnchor(pkg, "")
	for ch := range fv.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			if v.OnOptionDecl != nil {
				od, _ := syntax.CastOptionDecl(ch)
				v.OnOptionDecl(OptionDeclVisit{
					Decl:          od,
					TargetOptions: "google.protobuf.FileOptions",
					Anchor:        fileAnchor,
				})
			}
		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(ch)
			w.walkMessage(md, pkg, 1)
		case cst.KindEnumDecl:
			ed, _ := syntax.CastEnumDecl(ch)
			w.walkEnum(ed, pkg)
		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			w.walkExtend(xd, pkg, 0)
		case cst.KindServiceDecl:
			sd, _ := syntax.CastServiceDecl(ch)
			w.walkService(sd, pkg)
		}
	}
}

type fileWalker struct {
	v *FileVisitor
}

func extractDeclName(nm cst.Token, ok bool) (string, bool, span.Span) {
	if !ok {
		return "", false, span.Span{}
	}
	return nm.Text(), true, nm.Span()
}

func (w *fileWalker) walkMessage(md syntax.MessageDecl, parentScope protoreflect.FullName, depth int) {
	name, hasName, nameSpan := extractDeclName(md.NameToken())
	mv := MessageVisit{
		Decl:        md,
		Name:        name,
		HasName:     hasName,
		Span:        md.Node().Span(),
		NameSpan:    nameSpan,
		ParentScope: parentScope,
		FullName:    descriptor.JoinFullName(parentScope, name),
		Anchor:      descriptor.ScopeAnchor(parentScope, name),
		Depth:       depth,
	}
	if w.v.EnterMessage != nil && !w.v.EnterMessage(mv) {
		return
	}
	w.walkMessageBody(md.Node(), mv.FullName, mv.Anchor, depth)
	if w.v.LeaveMessage != nil {
		w.v.LeaveMessage(mv)
	}
}

func (w *fileWalker) walkGroup(
	gd syntax.GroupDecl,
	lexicalScope protoreflect.FullName,
	oneof *OneofMemberContext,
	isExtension bool,
	depth int,
) {
	name, hasName, nameSpan := extractDeclName(gd.NameToken())
	fieldName := asciiLower(name)
	fieldKind := SymbolField
	if isExtension {
		fieldKind = SymbolExtension
	}
	gv := GroupVisit{
		Decl:            gd,
		Name:            name,
		HasName:         hasName,
		Span:            gd.Node().Span(),
		NameSpan:        nameSpan,
		FieldName:       fieldName,
		LexicalScope:    lexicalScope,
		FieldFullName:   descriptor.JoinFullName(lexicalScope, fieldName),
		MessageFullName: descriptor.JoinFullName(lexicalScope, name),
		FieldKind:       fieldKind,
		IsExtension:     isExtension,
		Oneof:           oneof,
		FieldAnchor:     descriptor.ScopeAnchor(lexicalScope, fieldName),
		MessageAnchor:   descriptor.ScopeAnchor(lexicalScope, name),
		Depth:           depth,
	}
	if w.v.EnterGroup != nil && !w.v.EnterGroup(gv) {
		return
	}
	if w.v.OnCompactOptions != nil {
		if copts, ok := gd.Options(); ok {
			w.v.OnCompactOptions(CompactOptionsVisit{
				Options:       copts,
				TargetOptions: "google.protobuf.FieldOptions",
				Anchor:        gv.FieldAnchor,
			})
		}
	}
	w.walkMessageBody(gd.Node(), gv.MessageFullName, gv.MessageAnchor, depth)
	if w.v.LeaveGroup != nil {
		w.v.LeaveGroup(gv)
	}
}

func (w *fileWalker) walkField(
	fd syntax.FieldDecl,
	lexicalScope protoreflect.FullName,
	oneof *OneofMemberContext,
	isExtension bool,
) {
	name, hasName, nameSpan := extractDeclName(fd.NameToken())
	kind := SymbolField
	if isExtension {
		kind = SymbolExtension
	}
	fv := FieldVisit{
		Decl:         fd,
		Name:         name,
		HasName:      hasName,
		Span:         fd.Node().Span(),
		NameSpan:     nameSpan,
		LexicalScope: lexicalScope,
		FullName:     descriptor.JoinFullName(lexicalScope, name),
		Kind:         kind,
		IsExtension:  isExtension,
		Oneof:        oneof,
		Anchor:       descriptor.ScopeAnchor(lexicalScope, name),
	}
	if w.v.OnField != nil {
		w.v.OnField(fv)
	}
	if w.v.OnCompactOptions != nil {
		if copts, ok := fd.Options(); ok {
			fdCopy := fd
			w.v.OnCompactOptions(CompactOptionsVisit{
				Options:       copts,
				TargetOptions: "google.protobuf.FieldOptions",
				Anchor:        fv.Anchor,
				Field:         &fdCopy,
			})
		}
	}
}

func (w *fileWalker) walkMessageBody(
	body cst.Node,
	bodyScope protoreflect.FullName,
	bodyAnchor protoreflect.FullName,
	depth int,
) {
	var curOneof OneofVisit
	WalkMessageMembers(body, MessageMemberVisitor{
		OnOption: func(od syntax.OptionDecl) {
			if w.v.OnOptionDecl != nil {
				w.v.OnOptionDecl(OptionDeclVisit{
					Decl:          od,
					TargetOptions: "google.protobuf.MessageOptions",
					Anchor:        bodyAnchor,
				})
			}
		},
		OnField: func(fd syntax.FieldDecl, oneof *OneofMemberContext) {
			w.walkField(fd, bodyScope, oneof, false)
		},
		OnGroup: func(gd syntax.GroupDecl, oneof *OneofMemberContext) {
			w.walkGroup(gd, bodyScope, oneof, false, depth+1)
		},
		EnterOneof: func(od syntax.OneofDecl, idx int32) bool {
			name, hasName, nameSpan := extractDeclName(od.NameToken())
			curOneof = OneofVisit{
				Decl:        od,
				Name:        name,
				HasName:     hasName,
				Index:       idx,
				Span:        od.Node().Span(),
				NameSpan:    nameSpan,
				ParentScope: bodyScope,
				FullName:    descriptor.JoinFullName(bodyScope, name),
				Anchor:      descriptor.ScopeAnchor(bodyScope, name),
			}
			if w.v.EnterOneof != nil {
				return w.v.EnterOneof(curOneof)
			}
			return true
		},
		OnOneofOption: func(od syntax.OptionDecl, _ OneofMemberContext) {
			if w.v.OnOptionDecl != nil {
				w.v.OnOptionDecl(OptionDeclVisit{
					Decl:          od,
					TargetOptions: "google.protobuf.OneofOptions",
					Anchor:        curOneof.Anchor,
				})
			}
		},
		LeaveOneof: func(_ syntax.OneofDecl, _ int32) {
			if w.v.LeaveOneof != nil {
				w.v.LeaveOneof(curOneof)
			}
		},
		OnExtensions: func(xd syntax.ExtensionsDecl) {
			if w.v.OnExtensions != nil {
				w.v.OnExtensions(xd, bodyAnchor)
			}
			if w.v.OnCompactOptions != nil {
				if copts, ok := xd.Options(); ok {
					w.v.OnCompactOptions(CompactOptionsVisit{
						Options:       copts,
						TargetOptions: "google.protobuf.ExtensionRangeOptions",
						Anchor:        bodyAnchor,
					})
				}
			}
		},
		OnReserved: func(rd syntax.ReservedDecl) {
			if w.v.OnMessageReserved != nil {
				w.v.OnMessageReserved(rd, bodyScope)
			}
		},
		OnMessage: func(nmd syntax.MessageDecl) {
			w.walkMessage(nmd, bodyScope, depth+1)
		},
		OnEnum: func(ned syntax.EnumDecl) {
			w.walkEnum(ned, bodyScope)
		},
		OnExtend: func(xd syntax.ExtendDecl) {
			w.walkExtend(xd, bodyScope, depth)
		},
	})
}

func (w *fileWalker) walkEnum(ed syntax.EnumDecl, parentScope protoreflect.FullName) {
	name, hasName, nameSpan := extractDeclName(ed.NameToken())
	ev := EnumVisit{
		Decl:        ed,
		Name:        name,
		HasName:     hasName,
		Span:        ed.Node().Span(),
		NameSpan:    nameSpan,
		ParentScope: parentScope,
		FullName:    descriptor.JoinFullName(parentScope, name),
		Anchor:      descriptor.ScopeAnchor(parentScope, name),
	}
	if w.v.EnterEnum != nil && !w.v.EnterEnum(ev) {
		return
	}
	WalkEnumMembers(ed, EnumMemberVisitor{
		OnOption: func(od syntax.OptionDecl) {
			if w.v.OnOptionDecl != nil {
				w.v.OnOptionDecl(OptionDeclVisit{
					Decl:          od,
					TargetOptions: "google.protobuf.EnumOptions",
					Anchor:        ev.Anchor,
				})
			}
		},
		OnValue: func(valDecl syntax.EnumValueDecl) {
			vName, vHasName, vNameSpan := extractDeclName(valDecl.NameToken())
			vv := EnumValueVisit{
				Decl:       valDecl,
				Name:       vName,
				HasName:    vHasName,
				Span:       valDecl.Node().Span(),
				NameSpan:   vNameSpan,
				Parent:     parentScope,
				EnumParent: ev.FullName,
				FullName:   descriptor.JoinFullName(parentScope, vName),
				Anchor:     descriptor.ScopeAnchor(parentScope, vName),
			}
			if w.v.OnEnumValue != nil {
				w.v.OnEnumValue(vv)
			}
			if w.v.OnCompactOptions != nil {
				if copts, ok := valDecl.Options(); ok {
					w.v.OnCompactOptions(CompactOptionsVisit{
						Options:       copts,
						TargetOptions: "google.protobuf.EnumValueOptions",
						Anchor:        vv.Anchor,
					})
				}
			}
		},
		OnReserved: func(rd syntax.ReservedDecl) {
			if w.v.OnEnumReserved != nil {
				w.v.OnEnumReserved(rd, ev.FullName)
			}
		},
	})
	if w.v.LeaveEnum != nil {
		w.v.LeaveEnum(ev)
	}
}

func (w *fileWalker) walkExtend(xd syntax.ExtendDecl, lexicalScope protoreflect.FullName, enclosingDepth int) {
	xv := ExtendVisit{
		Decl:         xd,
		Span:         xd.Node().Span(),
		LexicalScope: lexicalScope,
		Anchor:       descriptor.ScopeAnchor(lexicalScope, ""),
	}
	if w.v.EnterExtend != nil && !w.v.EnterExtend(xv) {
		return
	}
	WalkExtendMembers(xd, ExtendMemberVisitor{
		OnField: func(fd syntax.FieldDecl) {
			w.walkField(fd, lexicalScope, nil, true)
		},
		OnGroup: func(gd syntax.GroupDecl) {
			w.walkGroup(gd, lexicalScope, nil, true, enclosingDepth+1)
		},
	})
	if w.v.LeaveExtend != nil {
		w.v.LeaveExtend(xv)
	}
}

func (w *fileWalker) walkService(sd syntax.ServiceDecl, pkg protoreflect.FullName) {
	name, hasName, nameSpan := extractDeclName(sd.NameToken())
	sv := ServiceVisit{
		Decl:     sd,
		Name:     name,
		HasName:  hasName,
		Span:     sd.Node().Span(),
		NameSpan: nameSpan,
		Package:  pkg,
		FullName: descriptor.JoinFullName(pkg, name),
		Anchor:   descriptor.ScopeAnchor(pkg, name),
	}
	if w.v.EnterService != nil && !w.v.EnterService(sv) {
		return
	}
	WalkServiceMembers(sd, ServiceMemberVisitor{
		OnOption: func(od syntax.OptionDecl) {
			if w.v.OnOptionDecl != nil {
				w.v.OnOptionDecl(OptionDeclVisit{
					Decl:          od,
					TargetOptions: "google.protobuf.ServiceOptions",
					Anchor:        sv.Anchor,
				})
			}
		},
		OnMethod: func(md syntax.MethodDecl) {
			mName, mHasName, mNameSpan := extractDeclName(md.NameToken())
			mv := MethodVisit{
				Decl:            md,
				Name:            mName,
				HasName:         mHasName,
				Span:            md.Node().Span(),
				NameSpan:        mNameSpan,
				ServiceFullName: sv.FullName,
				FullName:        descriptor.JoinFullName(sv.FullName, mName),
				Anchor:          descriptor.ScopeAnchor(sv.FullName, mName),
			}
			if w.v.OnMethod != nil {
				w.v.OnMethod(mv)
			}
			if w.v.OnOptionDecl != nil {
				for opt := range md.Options() {
					w.v.OnOptionDecl(OptionDeclVisit{
						Decl:          opt,
						TargetOptions: "google.protobuf.MethodOptions",
						Anchor:        mv.Anchor,
					})
				}
			}
		},
	})
	if w.v.LeaveService != nil {
		w.v.LeaveService(sv)
	}
}
