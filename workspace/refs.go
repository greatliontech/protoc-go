package workspace

import (
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type cstDeclEntry struct {
	fullName   protoreflect.FullName
	name       string
	parent     protoreflect.FullName
	enumParent protoreflect.FullName
	kind       compile.SymbolKind
	span       span.Span
	nameSpan   span.Span
	node       cst.Node
	deprecated bool
}

type refSegment struct {
	text string
	span span.Span
}

type fileRefOccurrence struct {
	targetFullName   protoreflect.FullName
	targetEnumParent protoreflect.FullName
	targetKind       compile.SymbolKind
	definingFile     string
	definingPkg      protoreflect.FullName
	lexicalPkg       protoreflect.FullName // package of lexical resolution anchor (file pkg or enclosing aggregate msg pkg)
	lexicalAnchor    protoreflect.FullName // lexical scope anchor passed to ResolveScopedName
	refSpan          span.Span
	identSpan        span.Span // terminal identifier span
	segs             []refSegment
	hasLeadingDot    bool
	isBracketed      bool
	isLexicalRef     bool // true for TypeRef and (ext)/[ext]/[ExtMsg] lexically scoped references
	lookupTypesOnly  bool // true when resolved with compile.LookupTypes
	allowOptionExt   bool // true when option-only extensions/fields are visible
}

func refMatchesSymbolFile(sym *SymbolInfo, refDefFile string) bool {
	return sym == nil || sym.File == "" || refDefFile == "" || sym.File == refDefFile
}

func descriptorFilePath(d protoreflect.Descriptor) string {
	if d == nil || d.ParentFile() == nil {
		return ""
	}
	return d.ParentFile().Path()
}

func (r fileRefOccurrence) packageSegmentCount() int {
	if r.definingPkg == "" || len(r.segs) == 0 {
		return 0
	}
	totalComps := fullNameComponentCount(r.targetFullName)
	pkgComps := fullNameComponentCount(r.definingPkg)
	declComps := totalComps - pkgComps
	if declComps < 1 || len(r.segs) <= declComps {
		return 0
	}
	return len(r.segs) - declComps
}

func newTokenRefOccurrence(
	tok cst.Token,
	targetFull protoreflect.FullName,
	targetKind compile.SymbolKind,
	definingFile string,
	definingPkg protoreflect.FullName,
) fileRefOccurrence {
	sp := tok.Span()
	return fileRefOccurrence{
		targetFullName: targetFull,
		targetKind:     targetKind,
		definingFile:   definingFile,
		definingPkg:    definingPkg,
		refSpan:        sp,
		identSpan:      sp,
		segs:           []refSegment{{text: tok.Text(), span: sp}},
	}
}

func newEnumTokenRefOccurrence(
	tok cst.Token,
	targetFull protoreflect.FullName,
	enumParent protoreflect.FullName,
	definingFile string,
	definingPkg protoreflect.FullName,
) fileRefOccurrence {
	occ := newTokenRefOccurrence(tok, targetFull, compile.SymbolEnumValue, definingFile, definingPkg)
	occ.targetEnumParent = enumParent
	return occ
}

func newNodeRefOccurrence(
	n cst.Node,
	targetFull protoreflect.FullName,
	targetKind compile.SymbolKind,
	definingFile string,
	definingPkg protoreflect.FullName,
	lexicalPkg protoreflect.FullName,
	lexicalAnchor protoreflect.FullName,
	isBracketed bool,
	isLexicalRef bool,
) fileRefOccurrence {
	segs, hasLeadingDot := extractNodeRefSegments(n, isBracketed)
	idSpan := n.Span()
	if len(segs) > 0 {
		idSpan = segs[len(segs)-1].span
	}
	return fileRefOccurrence{
		targetFullName: targetFull,
		targetKind:     targetKind,
		definingFile:   definingFile,
		definingPkg:    definingPkg,
		lexicalPkg:     lexicalPkg,
		lexicalAnchor:  lexicalAnchor,
		refSpan:        n.Span(),
		identSpan:      idSpan,
		segs:           segs,
		hasLeadingDot:  hasLeadingDot,
		isBracketed:    isBracketed,
		isLexicalRef:   isLexicalRef,
	}
}

func extractNodeRefSegments(n cst.Node, isBracketed bool) ([]refSegment, bool) {
	if !isBracketed {
		var segs []refSegment
		hasLeadingDot := false
		for tok := range n.Tokens() {
			if tok.Kind() == token.KindEOF {
				continue
			}
			if len(segs) == 0 && tok.Kind() == token.KindSymbol && tok.Text() == "." {
				hasLeadingDot = true
				continue
			}
			if tok.Kind() == token.KindIdent {
				segs = append(segs, refSegment{text: tok.Text(), span: tok.Span()})
			}
		}
		return segs, hasLeadingDot
	}

	type byteAt struct {
		b   byte
		off int
	}
	var chars []byteAt
	for tok := range n.ChildTokens() {
		if tok.Kind() != token.KindURLChars {
			continue
		}
		base := tok.Span().Start
		txt := tok.Text()
		for i := range len(txt) {
			chars = append(chars, byteAt{b: txt[i], off: base + i})
		}
	}
	if len(chars) == 0 {
		return nil, false
	}
	startIdx := 0
	for i := len(chars) - 1; i >= 0; i-- {
		if chars[i].b == '/' {
			startIdx = i + 1
			break
		}
	}
	hasLeadingDot := false
	if startIdx < len(chars) && chars[startIdx].b == '.' {
		hasLeadingDot = true
		startIdx++
	}
	var segs []refSegment
	for i := startIdx; i < len(chars); {
		if chars[i].b == '.' {
			i++
			continue
		}
		runStart := i
		var sb strings.Builder
		for i < len(chars) && chars[i].b != '.' {
			sb.WriteByte(chars[i].b)
			i++
		}
		segs = append(segs, refSegment{
			text: sb.String(),
			span: span.Span{
				Start: chars[runStart].off,
				End:   chars[i-1].off + 1,
			},
		})
	}
	return segs, hasLeadingDot
}

func matchSegmentAtOffset(segs []refSegment, offset int) int {
	for i, seg := range segs {
		if offset >= seg.span.Start && offset < seg.span.End {
			return i
		}
	}
	for i, seg := range segs {
		if offset == seg.span.End {
			return i
		}
	}
	return -1
}

func fullNameComponentCount(fn protoreflect.FullName) int {
	if fn == "" {
		return 0
	}
	return strings.Count(string(fn), ".") + 1
}

func stripTrailingComponents(fn protoreflect.FullName, count int) protoreflect.FullName {
	cur := fn
	for range count {
		cur = cur.Parent()
	}
	return cur
}

func matchPackagePrefixSpan(ref fileRefOccurrence, pkgName protoreflect.FullName) (span.Span, bool) {
	if pkgName == "" || ref.definingPkg != pkgName {
		return span.Span{}, false
	}
	pkgSegs := ref.packageSegmentCount()
	if pkgSegs <= 0 {
		return span.Span{}, false
	}
	return span.Span{
		Start: ref.segs[0].span.Start,
		End:   ref.segs[pkgSegs-1].span.End,
	}, true
}

func matchParentMessagePrefixSpan(ref fileRefOccurrence, parentMsg protoreflect.FullName) (span.Span, bool) {
	if parentMsg == "" || len(ref.segs) < 2 || !strings.HasPrefix(string(ref.targetFullName), string(parentMsg)+".") {
		return span.Span{}, false
	}
	totalComps := fullNameComponentCount(ref.targetFullName)
	parentComps := fullNameComponentCount(parentMsg)
	trailingAfterParent := totalComps - parentComps
	idx := len(ref.segs) - 1 - trailingAfterParent
	if idx >= 0 && idx < len(ref.segs)-1 && ref.segs[idx].text == string(parentMsg.Name()) {
		return ref.segs[idx].span, true
	}
	return span.Span{}, false
}

func indexCSTDeclarations(tree *syntax.Tree) []cstDeclEntry {
	if tree == nil {
		return nil
	}
	var out []cstDeclEntry
	compile.WalkFile(tree, &compile.FileVisitor{
		EnterMessage: func(mv compile.MessageVisit) bool {
			if !mv.HasName {
				return false
			}
			out = append(out, cstDeclEntry{
				fullName:   mv.FullName,
				name:       mv.Name,
				parent:     mv.ParentScope,
				kind:       compile.SymbolMessage,
				span:       mv.Span,
				nameSpan:   mv.NameSpan,
				node:       mv.Decl.Node(),
				deprecated: compile.HasDeprecatedOption(mv.Decl.Node()),
			})
			return true
		},
		EnterGroup: func(gv compile.GroupVisit) bool {
			if !gv.HasName {
				return false
			}
			dep := compile.HasDeprecatedOption(gv.Decl.Node())
			out = append(out,
				cstDeclEntry{
					fullName:   gv.FieldFullName,
					name:       gv.FieldName,
					parent:     gv.LexicalScope,
					kind:       gv.FieldKind,
					span:       gv.Span,
					nameSpan:   gv.NameSpan,
					node:       gv.Decl.Node(),
					deprecated: dep,
				},
				cstDeclEntry{
					fullName:   gv.MessageFullName,
					name:       gv.Name,
					parent:     gv.LexicalScope,
					kind:       compile.SymbolMessage,
					span:       gv.Span,
					nameSpan:   gv.NameSpan,
					node:       gv.Decl.Node(),
					deprecated: dep,
				},
			)
			return true
		},
		EnterOneof: func(ov compile.OneofVisit) bool {
			if ov.HasName {
				out = append(out, cstDeclEntry{
					fullName:   ov.FullName,
					name:       ov.Name,
					parent:     ov.ParentScope,
					kind:       compile.SymbolOneof,
					span:       ov.Span,
					nameSpan:   ov.NameSpan,
					node:       ov.Decl.Node(),
					deprecated: compile.HasDeprecatedOption(ov.Decl.Node()),
				})
			}
			return true
		},
		EnterEnum: func(ev compile.EnumVisit) bool {
			if !ev.HasName {
				return false
			}
			out = append(out, cstDeclEntry{
				fullName:   ev.FullName,
				name:       ev.Name,
				parent:     ev.ParentScope,
				kind:       compile.SymbolEnum,
				span:       ev.Span,
				nameSpan:   ev.NameSpan,
				node:       ev.Decl.Node(),
				deprecated: compile.HasDeprecatedOption(ev.Decl.Node()),
			})
			return true
		},
		EnterService: func(sv compile.ServiceVisit) bool {
			if !sv.HasName {
				return false
			}
			out = append(out, cstDeclEntry{
				fullName:   sv.FullName,
				name:       sv.Name,
				parent:     sv.Package,
				kind:       compile.SymbolService,
				span:       sv.Span,
				nameSpan:   sv.NameSpan,
				node:       sv.Decl.Node(),
				deprecated: compile.HasDeprecatedOption(sv.Decl.Node()),
			})
			return true
		},
		OnField: func(fv compile.FieldVisit) {
			if !fv.HasName {
				return
			}
			out = append(out, cstDeclEntry{
				fullName:   fv.FullName,
				name:       fv.Name,
				parent:     fv.LexicalScope,
				kind:       fv.Kind,
				span:       fv.Span,
				nameSpan:   fv.NameSpan,
				node:       fv.Decl.Node(),
				deprecated: compile.HasDeprecatedOption(fv.Decl.Node()),
			})
		},
		OnEnumValue: func(vv compile.EnumValueVisit) {
			if !vv.HasName {
				return
			}
			out = append(out, cstDeclEntry{
				fullName:   vv.FullName,
				name:       vv.Name,
				parent:     vv.Parent,
				enumParent: vv.EnumParent,
				kind:       compile.SymbolEnumValue,
				span:       vv.Span,
				nameSpan:   vv.NameSpan,
				node:       vv.Decl.Node(),
				deprecated: compile.HasDeprecatedOption(vv.Decl.Node()),
			})
		},
		OnMethod: func(mv compile.MethodVisit) {
			if !mv.HasName {
				return
			}
			out = append(out, cstDeclEntry{
				fullName:   mv.FullName,
				name:       mv.Name,
				parent:     mv.ServiceFullName,
				kind:       compile.SymbolMethod,
				span:       mv.Span,
				nameSpan:   mv.NameSpan,
				node:       mv.Decl.Node(),
				deprecated: compile.HasDeprecatedOption(mv.Decl.Node()),
			})
		},
	})
	return out
}

// collectFileReferences walks tree and resolves all type, extendee, RPC,
// custom/built-in option, default enum-value, and Any/[ext] aggregate
// references in filePath against compRes.
func (s *Snapshot) collectFileReferences(
	filePath string,
	tree *syntax.Tree,
	compRes *compile.Result,
) []fileRefOccurrence {
	if tree == nil || compRes == nil || compRes.Symbols() == nil {
		return nil
	}
	key := fileRefsKey{path: filePath, tree: tree, res: compRes}
	if s != nil {
		s.refsMu.RLock()
		if s.refs != nil {
			if cached, ok := s.refs[key]; ok {
				s.refsMu.RUnlock()
				return cached
			}
		}
		s.refsMu.RUnlock()
	}
	computed := s.computeFileReferences(filePath, tree, compRes)
	if s != nil {
		s.refsMu.Lock()
		if s.refs == nil {
			s.refs = make(map[fileRefsKey][]fileRefOccurrence, 4)
		}
		if existing, ok := s.refs[key]; ok {
			s.refsMu.Unlock()
			return existing
		}
		s.refs[key] = computed
		s.refsMu.Unlock()
	}
	return computed
}

type fileRefCollector struct {
	s        *Snapshot
	filePath string
	tree     *syntax.Tree
	compRes  *compile.Result
	syms     *compile.SymbolTable
	pkg      protoreflect.FullName
	mode     syntax.SyntaxMode
	rtDeps   map[string]bool
	optDeps  map[string]bool
	out      []fileRefOccurrence
}

func (s *Snapshot) computeFileReferences(
	filePath string,
	tree *syntax.Tree,
	compRes *compile.Result,
) []fileRefOccurrence {
	pkg := filePackage(tree)
	if s != nil {
		if u, err := s.parsedUnit(filePath); err == nil && u != nil && u.tree == tree {
			pkg = u.effectivePackage()
		}
	}
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	c := fileRefCollector{
		s:        s,
		filePath: filePath,
		tree:     tree,
		compRes:  compRes,
		syms:     compRes.Symbols(),
		pkg:      pkg,
		mode:     tree.Mode(),
		rtDeps:   rtDeps,
		optDeps:  optDeps,
	}
	c.collectFile()
	return c.out
}

func (c *fileRefCollector) collectFile() {
	compile.WalkFile(c.tree, &compile.FileVisitor{
		EnterExtend: func(xv compile.ExtendVisit) bool {
			if tr, ok := xv.Decl.Extendee(); ok {
				c.recordTypeRef(tr, xv.Anchor, compile.LookupAll, compile.SymbolMessage)
			}
			return true
		},
		OnField: func(fv compile.FieldVisit) {
			if mt, isMap := fv.Decl.MapType(); isMap {
				if kt, ok := mt.KeyType(); ok {
					c.recordTypeRef(kt, fv.Anchor, compile.LookupTypes, 0)
				}
				if vt, ok := mt.ValueType(); ok {
					c.recordTypeRef(vt, fv.Anchor, compile.LookupTypes, 0)
				}
			} else if tr, ok := fv.Decl.TypeRef(); ok {
				c.recordTypeRef(tr, fv.Anchor, compile.LookupTypes, 0)
			}
		},
		OnMethod: func(mv compile.MethodVisit) {
			if inT, ok := mv.Decl.Input(); ok {
				if tr, tOK := inT.TypeRef(); tOK {
					c.recordTypeRef(tr, mv.Anchor, compile.LookupAll, compile.SymbolMessage)
				}
			}
			if outT, ok := mv.Decl.Output(); ok {
				if tr, tOK := outT.TypeRef(); tOK {
					c.recordTypeRef(tr, mv.Anchor, compile.LookupAll, compile.SymbolMessage)
				}
			}
		},
		OnOptionDecl: func(ov compile.OptionDeclVisit) {
			if oname, ok := ov.Decl.Name(); ok {
				valEl, hasVal := ov.Decl.ValueElement()
				c.collectOptionRefs(oname, valEl, hasVal, protoreflect.FullName(ov.TargetOptions), ov.Anchor, nil)
			}
		},
		OnCompactOptions: func(cv compile.CompactOptionsVisit) {
			for entry := range cv.Options.Entries() {
				oname, ok := entry.Name()
				if !ok {
					continue
				}
				valEl, hasVal := entry.ValueElement()
				c.collectOptionRefs(oname, valEl, hasVal, protoreflect.FullName(cv.TargetOptions), cv.Anchor, cv.Field)
			}
		},
	})
}

func (c *fileRefCollector) recordTypeRef(
	tr syntax.TypeRef,
	anchor protoreflect.FullName,
	lookupMode compile.ResolveMode,
	wantKind compile.SymbolKind,
) {
	if _, isScalar := tr.Scalar(c.mode); isScalar {
		return
	}
	raw := tr.Text()
	if raw == "" {
		return
	}
	res := c.syms.Resolve(c.filePath, c.rtDeps, c.optDeps, raw, anchor, lookupMode, false)
	var targetFull protoreflect.FullName
	var targetKind compile.SymbolKind
	var defFile string
	if res.Status == compile.LookupOK && res.Symbol != nil {
		targetFull = res.Symbol.FullName
		targetKind = res.Symbol.Kind
		defFile = res.Symbol.File
		if wantKind != 0 && targetKind != wantKind {
			reboundFile, found := c.s.findVisibleKindInClosure(c.filePath, defFile, targetFull, wantKind, c.rtDeps, c.optDeps, false, c.compRes)
			if !found {
				return
			}
			targetKind = wantKind
			defFile = reboundFile
		} else if wantKind == 0 && lookupMode == compile.LookupTypes && (!slotAcceptsSymbolKind(refSlotType, targetKind) || res.Symbol.IsSynthetic) {
			reboundKind, reboundFile, found := c.s.findVisibleTypeInClosure(c.filePath, defFile, targetFull, c.rtDeps, c.compRes)
			if !found {
				return
			}
			targetKind = reboundKind
			defFile = reboundFile
		}
	} else if res.Status == compile.LookupNotImported {
		candFull := res.ResolvedName
		if candFull == "" && res.Unimported != nil {
			candFull = res.Unimported.FullName
		}
		var preferred string
		if res.Unimported != nil {
			preferred = res.Unimported.File
		}
		if wantKind != 0 {
			if reboundFile, found := c.s.findVisibleKindInClosure(c.filePath, preferred, candFull, wantKind, c.rtDeps, c.optDeps, false, c.compRes); found {
				targetFull = candFull
				targetKind = wantKind
				defFile = reboundFile
			}
		} else if lookupMode == compile.LookupTypes && (res.Unimported == nil || !slotAcceptsSymbolKind(refSlotType, res.Unimported.Kind) || res.Unimported.IsSynthetic) {
			if reboundKind, reboundFile, found := c.s.findVisibleTypeInClosure(c.filePath, preferred, candFull, c.rtDeps, c.compRes); found {
				targetFull = candFull
				targetKind = reboundKind
				defFile = reboundFile
			}
		}
	}
	if targetFull == "" {
		return
	}
	occ := newNodeRefOccurrence(
		tr.Node(),
		targetFull,
		targetKind,
		defFile,
		c.s.definingPackageOfFile(defFile, c.compRes),
		c.pkg,
		anchor,
		false,
		true,
	)
	occ.lookupTypesOnly = lookupMode == compile.LookupTypes
	c.out = append(c.out, occ)
}

func (c *fileRefCollector) collectOptionRefs(
	oname syntax.OptionName,
	valEl cst.Element,
	hasVal bool,
	optionsMsgFull protoreflect.FullName,
	anchor protoreflect.FullName,
	fieldForDefault *syntax.FieldDecl,
) {
	canon := oname.Canonical()
	if fieldForDefault != nil && canon == "default" && hasVal {
		c.collectDefaultEnumOptionRef(valEl, *fieldForDefault, anchor)
		return
	}
	if fieldForDefault != nil && canon == "json_name" {
		return
	}

	curMsg := c.s.lookupOptionsMessageDescriptorInClosure(c.filePath, c.rtDeps, c.optDeps, optionsMsgFull, false, c.compRes)
	var leafFD protoreflect.FieldDescriptor
	atRoot := true
	for part := range oname.Parts() {
		rawPart := part.Text()
		if rawPart == "" {
			break
		}
		if part.IsExtension() {
			var extFD protoreflect.FieldDescriptor
			innerNode := part.Node()
			if q, ok := part.Qualified(); ok {
				innerNode = q.Node()
			}
			if extFull, extKind, extFile, ok := c.s.resolveExtensionSlotRef(c.filePath, c.rtDeps, c.optDeps, rawPart, anchor, c.compRes); ok {
				if curMsg != nil && extFull.Parent() == curMsg.FullName() {
					if fd := curMsg.Fields().ByName(extFull.Name()); fd != nil {
						occ := newNodeRefOccurrence(
							innerNode,
							fd.FullName(),
							compile.SymbolField,
							descriptorFilePath(fd),
							fd.ParentFile().Package(),
							c.pkg,
							anchor,
							false,
							true,
						)
						occ.allowOptionExt = true
						c.out = append(c.out, occ)
						extFD = fd
					}
				}
				if extFD == nil && slotAcceptsSymbolKind(refSlotExtension, extKind) {
					occ := newNodeRefOccurrence(
						innerNode,
						extFull,
						extKind,
						extFile,
						c.s.definingPackageOfFile(extFile, c.compRes),
						c.pkg,
						anchor,
						false,
						true,
					)
					occ.allowOptionExt = true
					c.out = append(c.out, occ)
					extFD = c.s.findExtensionFieldDescriptorInFile(extFile, extFull, c.compRes)
				}
			}
			leafFD = extFD
			atRoot = false
			if extFD != nil && (extFD.Kind() == protoreflect.MessageKind || extFD.Kind() == protoreflect.GroupKind) {
				curMsg = extFD.Message()
			} else {
				curMsg = nil
			}
		} else {
			if atRoot && rawPart == "features" && (curMsg == nil || curMsg.Fields().ByName("features") == nil) {
				leafFD = nil
				atRoot = false
				curMsg = c.s.lookupOptionsMessageDescriptorInClosure(c.filePath, c.rtDeps, c.optDeps, "google.protobuf.FeatureSet", false, c.compRes)
				continue
			}
			if curMsg == nil {
				leafFD = nil
				break
			}
			fd := curMsg.Fields().ByName(protoreflect.Name(rawPart))
			if fd == nil {
				leafFD = nil
				break
			}
			c.out = append(c.out, newNodeRefOccurrence(
				part.Node(),
				fd.FullName(),
				compile.SymbolField,
				descriptorFilePath(fd),
				fd.ParentFile().Package(),
				"",
				"",
				false,
				false,
			))
			leafFD = fd
			atRoot = false
			if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
				curMsg = fd.Message()
			} else {
				curMsg = nil
			}
		}
	}

	if !hasVal || leafFD == nil {
		return
	}
	if leafFD.Kind() == protoreflect.EnumKind && leafFD.Enum() != nil {
		if tok, ok := valEl.AsToken(); ok && tok.Kind() == token.KindIdent {
			if ev := leafFD.Enum().Values().ByName(protoreflect.Name(tok.Text())); ev != nil {
				c.out = append(c.out, newEnumTokenRefOccurrence(
					tok,
					ev.FullName(),
					leafFD.Enum().FullName(),
					descriptorFilePath(ev),
					ev.ParentFile().Package(),
				))
			}
		}
	} else if (leafFD.Kind() == protoreflect.MessageKind || leafFD.Kind() == protoreflect.GroupKind) && leafFD.Message() != nil {
		if nd, ok := valEl.AsNode(); ok && nd.Kind() == cst.KindMessageLiteral {
			ml, _ := syntax.CastMessageLiteral(nd)
			c.collectAggregateRefs(ml, leafFD.Message())
		}
	}
}

func (c *fileRefCollector) collectDefaultEnumOptionRef(
	valEl cst.Element,
	fd syntax.FieldDecl,
	anchor protoreflect.FullName,
) {
	tok, ok := valEl.AsToken()
	if !ok || tok.Kind() != token.KindIdent {
		return
	}
	tr, tOK := fd.TypeRef()
	if !tOK {
		return
	}
	if _, isSc := tr.Scalar(c.mode); isSc {
		return
	}
	tRes := c.syms.Resolve(c.filePath, c.rtDeps, c.optDeps, tr.Text(), anchor, compile.LookupTypes, false)
	var enumFull protoreflect.FullName
	var enumFile string
	if tRes.Status == compile.LookupOK && tRes.Symbol != nil {
		if slotAcceptsSymbolKind(refSlotEnum, tRes.Symbol.Kind) {
			enumFull = tRes.Symbol.FullName
			enumFile = tRes.Symbol.File
		} else if !slotAcceptsSymbolKind(refSlotType, tRes.Symbol.Kind) || tRes.Symbol.IsSynthetic {
			if reboundFile, found := c.s.findVisibleKindInClosure(c.filePath, tRes.Symbol.File, tRes.Symbol.FullName, compile.SymbolEnum, c.rtDeps, c.optDeps, false, c.compRes); found {
				enumFull = tRes.Symbol.FullName
				enumFile = reboundFile
			}
		}
	}
	if enumFull != "" && enumFile != "" {
		if evSym, ok := c.syms.LookupEnumValueInFile(enumFile, enumFull, tok.Text()); ok {
			c.out = append(c.out, newEnumTokenRefOccurrence(
				tok,
				evSym.FullName,
				enumFull,
				evSym.File,
				c.s.definingPackageOfFile(evSym.File, c.compRes),
			))
		}
	}
}

func (c *fileRefCollector) collectAggregateRefs(
	ml syntax.MessageLiteral,
	md protoreflect.MessageDescriptor,
) {
	if md == nil {
		return
	}
	anchor := md.FullName()
	for mf := range ml.Fields() {
		fname, hasName := mf.Name()
		if !hasName {
			continue
		}
		valEl, hasVal := mf.ValueElement()
		if fname.IsBracketed() {
			c.collectBracketedAggregateFieldRef(md, anchor, fname, valEl, hasVal)
			continue
		}

		idTok, hasId := fname.IdentToken()
		if !hasId {
			continue
		}
		rawName := idTok.Text()
		fd := md.Fields().ByName(protoreflect.Name(rawName))
		if fd == nil {
			fd = md.Fields().ByTextName(rawName)
		}
		if fd == nil {
			continue
		}
		if !md.IsMapEntry() {
			c.out = append(c.out, newTokenRefOccurrence(
				idTok,
				fd.FullName(),
				compile.SymbolField,
				descriptorFilePath(fd),
				fd.ParentFile().Package(),
			))
		}
		if hasVal {
			c.collectAggregateFieldValue(valEl, fd)
		}
	}
}

func (c *fileRefCollector) collectBracketedAggregateFieldRef(
	curMD protoreflect.MessageDescriptor,
	anchor protoreflect.FullName,
	fname syntax.MessageFieldName,
	valEl cst.Element,
	hasVal bool,
) {
	urlPrefix, fullType := fname.SplitBracketed()
	if urlPrefix != "" {
		if curMD.FullName() != descriptor.AnyFullName ||
			!descriptor.IsStandardAnyTypeURLDomain(urlPrefix) {
			return
		}
		cleanType := strings.TrimPrefix(fullType, ".")
		if cleanType == "" {
			return
		}
		res := c.syms.Resolve(c.filePath, c.rtDeps, c.optDeps, "."+cleanType, "", compile.LookupAll, false)
		var anyMsgFull protoreflect.FullName
		var anyMsgFile string
		if res.Status == compile.LookupOK && res.Symbol != nil {
			if slotAcceptsSymbolKind(refSlotMessage, res.Symbol.Kind) {
				anyMsgFull = res.Symbol.FullName
				anyMsgFile = res.Symbol.File
			} else if reboundFile, found := c.s.findKindInClosure(c.filePath, res.Symbol.File, res.Symbol.FullName, compile.SymbolMessage, c.rtDeps, c.optDeps, false, false, c.compRes); found {
				anyMsgFull = res.Symbol.FullName
				anyMsgFile = reboundFile
			}
		} else if res.Status == compile.LookupNotImported || res.Status == compile.LookupNotFound {
			var preferred string
			if res.Unimported != nil {
				preferred = res.Unimported.File
			}
			if reboundFile, found := c.s.findKindInClosure(c.filePath, preferred, protoreflect.FullName(cleanType), compile.SymbolMessage, c.rtDeps, c.optDeps, false, false, c.compRes); found {
				anyMsgFull = protoreflect.FullName(cleanType)
				anyMsgFile = reboundFile
			}
		}
		if anyMsgFull != "" && anyMsgFile != "" {
			c.out = append(c.out, newNodeRefOccurrence(
				fname.Node(),
				anyMsgFull,
				compile.SymbolMessage,
				anyMsgFile,
				c.s.definingPackageOfFile(anyMsgFile, c.compRes),
				"",
				"",
				true,
				false,
			))
			if hasVal {
				c.collectAggregateMessageValue(valEl, c.s.findMessageDescriptorInFile(anyMsgFile, anyMsgFull, c.compRes))
			}
		}
		return
	}

	enclosingLexPkg := curMD.ParentFile().Package()
	extFull, extKind, extFile, ok := c.s.resolveExtensionSlotRef(c.filePath, c.rtDeps, c.optDeps, fullType, anchor, c.compRes)
	if !ok {
		return
	}
	if slotAcceptsSymbolKind(refSlotExtension, extKind) {
		occ := newNodeRefOccurrence(
			fname.Node(),
			extFull,
			extKind,
			extFile,
			c.s.definingPackageOfFile(extFile, c.compRes),
			enclosingLexPkg,
			anchor,
			true,
			true,
		)
		occ.allowOptionExt = true
		c.out = append(c.out, occ)
		if hasVal {
			c.collectAggregateFieldValue(valEl, c.s.findExtensionFieldDescriptorInFile(extFile, extFull, c.compRes))
		}
	} else if descriptor.IsMessageSetDescriptor(curMD) {
		msgFile := extFile
		hasMsg := slotAcceptsSymbolKind(refSlotMessage, extKind)
		if !hasMsg {
			msgFile, hasMsg = c.s.findKindInClosure(c.filePath, extFile, extFull, compile.SymbolMessage, c.rtDeps, c.optDeps, false, false, c.compRes)
		}
		if hasMsg {
			msgMD := c.s.findMessageDescriptorInFile(msgFile, extFull, c.compRes)
			if isMessageSetExtensionMessage(msgMD, curMD.FullName()) {
				occ := newNodeRefOccurrence(
					fname.Node(),
					extFull,
					compile.SymbolMessage,
					msgFile,
					c.s.definingPackageOfFile(msgFile, c.compRes),
					enclosingLexPkg,
					anchor,
					true,
					true,
				)
				occ.allowOptionExt = true
				c.out = append(c.out, occ)
				if hasVal {
					c.collectAggregateMessageValue(valEl, msgMD)
				}
			}
		}
	}
}

func (c *fileRefCollector) collectAggregateMessageValue(valEl cst.Element, subMD protoreflect.MessageDescriptor) {
	if subMD == nil {
		return
	}
	nd, ok := valEl.AsNode()
	if !ok {
		return
	}
	switch nd.Kind() {
	case cst.KindMessageLiteral:
		subML, _ := syntax.CastMessageLiteral(nd)
		c.collectAggregateRefs(subML, subMD)
	case cst.KindArrayLiteral:
		ll, _ := syntax.CastArrayLiteral(nd)
		for elem := range ll.Elements() {
			if end, eOK := elem.AsNode(); eOK && end.Kind() == cst.KindMessageLiteral {
				subML, _ := syntax.CastMessageLiteral(end)
				c.collectAggregateRefs(subML, subMD)
			}
		}
	}
}

func (c *fileRefCollector) collectAggregateFieldValue(valEl cst.Element, fd protoreflect.FieldDescriptor) {
	if fd == nil {
		return
	}
	if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
		ed := fd.Enum()
		recordEnumTok := func(tok cst.Token) {
			if tok.Kind() != token.KindIdent {
				return
			}
			if ev := ed.Values().ByName(protoreflect.Name(tok.Text())); ev != nil {
				c.out = append(c.out, newEnumTokenRefOccurrence(
					tok,
					ev.FullName(),
					ed.FullName(),
					descriptorFilePath(ev),
					ev.ParentFile().Package(),
				))
			}
		}
		if tok, tOK := valEl.AsToken(); tOK {
			recordEnumTok(tok)
		} else if nd, nOK := valEl.AsNode(); nOK && nd.Kind() == cst.KindArrayLiteral {
			ll, _ := syntax.CastArrayLiteral(nd)
			for elem := range ll.Elements() {
				if tok, tOK := elem.AsToken(); tOK {
					recordEnumTok(tok)
				}
			}
		}
	} else if (fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind) && fd.Message() != nil {
		c.collectAggregateMessageValue(valEl, fd.Message())
	}
}
